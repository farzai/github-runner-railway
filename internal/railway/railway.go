// Package railway is the small part of Railway's GraphQL API the controller uses: one
// service per runner, created with its JIT config, deployed once and deleted when done.
// A project token (Project-Access-Token header, not Bearer) reaches only its own project;
// it can delete a service only when the delete names the environment.
package railway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/farzai/github-runner-railway/internal/reconcile"
)

// Backboard sits behind Cloudflare, which refuses a bot user agent with error 1010.
const browserUA = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"

// Config is the project the runner services live in and the name prefixes of the pools.
type Config struct {
	URL           string // default https://backboard.railway.com/graphql/v2
	Token         string
	ProjectID     string
	EnvironmentID string
	Prefixes      []string // one per pool; service names start with one, e.g. "rr-"
	MemoryGB      float64  // memory limit of each runner service; 0 leaves Railway's
	VCPUs         float64  // vCPU limit of each runner service; 0 leaves Railway's
	HTTP          *http.Client
}

// Client talks to Railway.
type Client struct {
	calls atomic.Int64 // API requests sent
	cfg   Config
}

// New builds a Client.
func New(cfg Config) *Client {
	if cfg.URL == "" {
		cfg.URL = "https://backboard.railway.com/graphql/v2"
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	// the token must go only where it was pointed: never follow a redirect
	// (on a copy: the caller's client, maybe http.DefaultClient, is not ours to change)
	hc := *cfg.HTTP
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	cfg.HTTP = &hc
	return &Client{cfg: cfg}
}

func (c *Client) do(ctx context.Context, query string, vars map[string]any, into any) error {
	c.calls.Add(1)
	body, _ := json.Marshal(map[string]any{"query": query, "variables": vars})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.cfg.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Project-Access-Token", c.cfg.Token)
	req.Header.Set("User-Agent", browserUA)
	res, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("railway: %w", scrub(err, c.cfg.Token))
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4<<20))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("railway: HTTP %d", res.StatusCode)
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("railway: undecodable answer")
	}
	if len(env.Errors) > 0 {
		return fmt.Errorf("railway: %s", strings.ReplaceAll(env.Errors[0].Message, c.cfg.Token, "[redacted]"))
	}
	if into != nil {
		return json.Unmarshal(env.Data, into)
	}
	return nil
}

func scrub(err error, token string) error {
	if token == "" {
		return err
	}
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), token, "[redacted]"))
}

const listQuery = `query($p:String!){project(id:$p){services{edges{node{id name createdAt serviceInstances{edges{node{environmentId latestDeployment{status}}}}}}}}}`

// runnerName is what follows the prefix in a runner service's name: the scope hash and a random
// part, six lowercase hex digits each (controller.create).
var runnerName = regexp.MustCompile(`^[0-9a-f]{6}-[0-9a-f]{6}$`)

// List is every pool's runner services (by name prefix), from one listing, with whether their
// container has ended.
func (c *Client) List(ctx context.Context) ([]reconcile.Service, error) {
	var d struct {
		Project struct {
			Services struct {
				Edges []struct {
					Node struct {
						ID               string    `json:"id"`
						Name             string    `json:"name"`
						CreatedAt        time.Time `json:"createdAt"`
						ServiceInstances struct {
							Edges []struct {
								Node struct {
									EnvironmentID    string `json:"environmentId"`
									LatestDeployment *struct {
										Status string `json:"status"`
									} `json:"latestDeployment"`
								} `json:"node"`
							} `json:"edges"`
						} `json:"serviceInstances"`
					} `json:"node"`
				} `json:"edges"`
			} `json:"services"`
		} `json:"project"`
	}
	if err := c.do(ctx, listQuery, map[string]any{"p": c.cfg.ProjectID}, &d); err != nil {
		return nil, err
	}
	var out []reconcile.Service
	for _, e := range d.Project.Services.Edges {
		n := e.Node
		// only the exact names the controller makes: a shared service that merely starts with the
		// prefix (rr-postgres) must never be listed, counted or deleted
		rest, ok := c.runnerRest(n.Name)
		if !ok {
			continue
		}
		s := reconcile.Service{ID: n.ID, Name: n.Name, CreatedAt: n.CreatedAt, ScopeHash: rest[:6]}
		for _, in := range n.ServiceInstances.Edges {
			if in.Node.EnvironmentID == c.cfg.EnvironmentID && in.Node.LatestDeployment != nil {
				switch in.Node.LatestDeployment.Status {
				case "FAILED", "CRASHED", "REMOVED", "REMOVING", "COMPLETED", "SKIPPED":
					s.Exited = true
				}
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// runnerRest is what follows a pool's prefix in name, when name is exactly a runner service name
// of one of the pools.
func (c *Client) runnerRest(name string) (string, bool) {
	for _, p := range c.cfg.Prefixes {
		if rest, ok := strings.CutPrefix(name, p); ok && runnerName.MatchString(rest) {
			return rest, true
		}
	}
	return "", false
}

// Create makes a runner service of the pool (its image, in its region) with vars, never restarted,
// capped at the configured limits, and deploys it once. A service that cannot be configured or
// capped is deleted, not left half-made.
func (c *Client) Create(ctx context.Context, pool reconcile.Pool, name string, vars map[string]string) (string, error) {
	var created struct {
		ServiceCreate struct {
			ID string `json:"id"`
		} `json:"serviceCreate"`
	}
	in := map[string]any{"projectId": c.cfg.ProjectID, "environmentId": c.cfg.EnvironmentID, "name": name,
		"source": map[string]any{"image": pool.Image}, "variables": vars}
	if err := c.do(ctx, `mutation($i:ServiceCreateInput!){serviceCreate(input:$i){id name}}`, map[string]any{"i": in}, &created); err != nil {
		return "", err
	}
	id := created.ServiceCreate.ID
	fail := func(err error) (string, error) {
		_ = c.Delete(ctx, id)
		return "", err
	}
	// One replica. With a region, it is placed there through multiRegionConfig, the shape Railway
	// records on the deployment; without one, Railway uses the workspace's preferred region.
	instance := map[string]any{"restartPolicyType": "NEVER", "numReplicas": 1}
	if pool.Region != "" {
		delete(instance, "numReplicas")
		instance["multiRegionConfig"] = map[string]any{pool.Region: map[string]any{"numReplicas": 1}}
	}
	if err := c.do(ctx, `mutation($s:String!,$e:String!,$i:ServiceInstanceUpdateInput!){serviceInstanceUpdate(serviceId:$s,environmentId:$e,input:$i)}`,
		map[string]any{"s": id, "e": c.cfg.EnvironmentID, "i": instance}, nil); err != nil {
		return fail(err)
	}
	if err := c.limit(ctx, id); err != nil {
		return fail(err)
	}
	if err := c.do(ctx, `mutation($s:String!,$e:String!){serviceInstanceDeployV2(serviceId:$s,environmentId:$e)}`,
		map[string]any{"s": id, "e": c.cfg.EnvironmentID}, nil); err != nil {
		return fail(err)
	}
	return id, nil
}

// ErrLimits is Create failing because Railway did not take the configured limits. They are the same
// for every runner, so the next Create would fail as well.
var ErrLimits = errors.New("resource limits (RUNNER_MEMORY_GB, RUNNER_VCPUS)")

// limit sets the configured memory and vCPU limits on a new service before its first deploy.
// A limit that is not set is left out, so Railway keeps its own value; with neither set, no call
// is made. Railway answering false counts as a refusal: the runner must not start uncapped. Every
// failure is an ErrLimits.
func (c *Client) limit(ctx context.Context, id string) error {
	in := map[string]any{"serviceId": id, "environmentId": c.cfg.EnvironmentID}
	if c.cfg.MemoryGB > 0 {
		in["memoryGB"] = c.cfg.MemoryGB
	}
	if c.cfg.VCPUs > 0 {
		in["vCPUs"] = c.cfg.VCPUs
	}
	if len(in) == 2 {
		return nil
	}
	var d struct {
		Applied bool `json:"serviceInstanceLimitsUpdate"`
	}
	if err := c.do(ctx, `mutation($i:ServiceInstanceLimitsUpdateInput!){serviceInstanceLimitsUpdate(input:$i)}`, map[string]any{"i": in}, &d); err != nil {
		return fmt.Errorf("%w: %w", ErrLimits, err)
	}
	if !d.Applied {
		return fmt.Errorf("%w: railway: not applied", ErrLimits)
	}
	return nil
}

// Delete removes a service from the environment.
func (c *Client) Delete(ctx context.Context, id string) error {
	return c.do(ctx, `mutation($i:String!,$e:String){serviceDelete(id:$i,environmentId:$e)}`, map[string]any{"i": id, "e": c.cfg.EnvironmentID}, nil)
}

// Calls is the number of API requests sent so far.
func (c *Client) Calls() int64 { return c.calls.Load() }
