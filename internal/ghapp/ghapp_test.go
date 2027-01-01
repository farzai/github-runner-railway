package ghapp

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/farzai/github-runner-railway/internal/reconcile"
)

func testKey(t *testing.T) (string, *rsa.PrivateKey) {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(k)})), k
}

type fake struct {
	mu     sync.Mutex
	reqs   []string
	auths  []string
	bodies []string
	h      func(w http.ResponseWriter, r *http.Request)
}

func newGH(t *testing.T, f *fake) *Client {
	t.Helper()
	pemKey, _ := testKey(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqs = append(f.reqs, r.Method+" "+r.URL.RequestURI())
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		b, _ := io.ReadAll(r.Body)
		f.bodies = append(f.bodies, string(b))
		f.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			io.WriteString(w, `{"id":55}`)
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			io.WriteString(w, `{"token":"inst-tok","expires_at":"2099-01-01T00:00:00Z"}`)
		default:
			f.h(w, r)
		}
	}))
	t.Cleanup(ts.Close)
	c, err := New(Config{AppID: "123", PrivateKey: pemKey, BaseURL: ts.URL, Labels: []string{"railway", "railway-pg"}, RunnerGroupID: 7})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

var org = reconcile.Scope{Kind: "org", Owner: "acme"}
var repo = reconcile.Scope{Kind: "repo", Owner: "acme", Repo: "app"}

func TestAppJWTIsSignedWithTheKeyAndShortLived(t *testing.T) {
	pemKey, key := testKey(t)
	c, err := New(Config{AppID: "123", PrivateKey: pemKey, BaseURL: "http://x", Labels: []string{"l"}})
	if err != nil {
		t.Fatal(err)
	}
	jwt, err := c.appJWT()
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("jwt %q", jwt)
	}
	var claims struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
		Exp int64  `json:"exp"`
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	json.Unmarshal(raw, &claims)
	if claims.Iss != "123" || claims.Exp-claims.Iat > 11*60+60 {
		t.Errorf("claims %+v", claims)
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	if err := verifyRS256(&key.PublicKey, parts[0]+"."+parts[1], sig); err != nil {
		t.Errorf("signature: %v", err)
	}
}

func TestANewClientRefusesAMissingOrBrokenKey(t *testing.T) {
	if _, err := New(Config{AppID: "1", PrivateKey: "", Labels: []string{"l"}}); err == nil {
		t.Error("empty key")
	}
	if _, err := New(Config{AppID: "", PrivateKey: "x", Labels: []string{"l"}}); err == nil {
		t.Error("no app id")
	}
	if _, err := New(Config{AppID: "1", PrivateKey: "not a pem", Labels: []string{"l"}}); err == nil {
		t.Error("garbage key")
	}
}

func TestAPEMWithEscapedNewlinesIsAccepted(t *testing.T) {
	pemKey, _ := testKey(t)
	if _, err := New(Config{AppID: "1", PrivateKey: strings.ReplaceAll(pemKey, "\n", `\n`), Labels: []string{"l"}}); err != nil {
		t.Errorf("a key pasted into a Railway variable keeps its newlines escaped: %v", err)
	}
}

func TestJITConfigForAnOrgUsesTheGroupAndLabelsAndTheInstallationToken(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"runner":{"id":9},"encoded_jit_config":"ENC"}`)
	}}
	c := newGH(t, f)
	enc, id, err := c.JITConfig(context.Background(), org, "rr-abc-1", "railway")
	if err != nil || enc != "ENC" || id != 9 {
		t.Fatalf("enc %q id %d err %v", enc, id, err)
	}
	last := len(f.reqs) - 1
	if f.reqs[last] != "POST /orgs/acme/actions/runners/generate-jitconfig" || f.auths[last] != "Bearer inst-tok" {
		t.Errorf("request %q auth %q", f.reqs[last], f.auths[last])
	}
	var body struct {
		Name          string   `json:"name"`
		RunnerGroupID int      `json:"runner_group_id"`
		Labels        []string `json:"labels"`
	}
	json.Unmarshal([]byte(f.bodies[last]), &body)
	if body.Name != "rr-abc-1" || body.RunnerGroupID != 7 || strings.Join(body.Labels, ",") != "self-hosted,linux,x64,railway" {
		t.Errorf("body %+v", body)
	}
}

func TestJITConfigForARepoUsesTheRepoEndpointAndTheDefaultGroup(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"encoded_jit_config":"E2"}`) }}
	c := newGH(t, f)
	if _, _, err := c.JITConfig(context.Background(), repo, "rr-x", "railway-pg"); err != nil {
		t.Fatal(err)
	}
	last := len(f.reqs) - 1
	if f.reqs[last] != "POST /repos/acme/app/actions/runners/generate-jitconfig" {
		t.Errorf("request %q", f.reqs[last])
	}
	if !strings.Contains(f.bodies[last], `"runner_group_id":1`) {
		t.Errorf("body %s: a repository's runner is in the default group", f.bodies[last])
	}
}

func TestInstallationTokensAreCachedPerOwner(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"total_count":0,"runners":[]}`) }}
	c := newGH(t, f)
	for i := 0; i < 3; i++ {
		if _, err := c.Runners(context.Background(), org); err != nil {
			t.Fatal(err)
		}
	}
	n := 0
	for _, r := range f.reqs {
		if strings.HasSuffix(r, "/access_tokens") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d token requests, want 1", n)
	}
}

func TestRunnersAreListedAcrossPages(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "2" {
			io.WriteString(w, `{"total_count":3,"runners":[{"id":3,"name":"c","busy":true}]}`)
			return
		}
		w.Header().Set("Link", `<`+"http://"+r.Host+r.URL.Path+`?per_page=100&page=2>; rel="next"`)
		io.WriteString(w, `{"total_count":3,"runners":[{"id":1,"name":"a","busy":false},{"id":2,"name":"b","busy":false}]}`)
	}}
	c := newGH(t, f)
	rs, err := c.Runners(context.Background(), repo)
	if err != nil || len(rs) != 3 || !rs[2].Busy {
		t.Errorf("runners %+v err %v", rs, err)
	}
}

func TestDeletingABusyRunnerIsErrBusy(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		io.WriteString(w, `{"message":"Bad request - Runner is busy"}`)
	}}
	c := newGH(t, f)
	if err := c.DeleteRunner(context.Background(), org, 4); !errors.Is(err, ErrBusy) {
		t.Errorf("err %v, want ErrBusy", err)
	}
}

// GitHub drops a JIT runner by itself once its job is done, maybe just before it is removed here.
func TestDeletingARunnerThatIsAlreadyGoneIsNoError(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"message":"Not Found"}`)
	}}
	c := newGH(t, f)
	if err := c.DeleteRunner(context.Background(), org, 4); err != nil {
		t.Errorf("err %v, want none", err)
	}
}

func TestQueuedJobsCountOnlyQueuedJobsWithOurLabelInTheScopesRepos(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/installation/repositories":
			io.WriteString(w, `{"total_count":2,"repositories":[{"name":"a","owner":{"login":"acme"}},{"name":"other","owner":{"login":"someone"}}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "queued":
			io.WriteString(w, `{"workflow_runs":[{"id":11}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			io.WriteString(w, `{"workflow_runs":[{"id":12}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/11/jobs"):
			io.WriteString(w, `{"jobs":[{"id":1,"status":"queued","labels":["self-hosted","railway"],"created_at":"2026-10-17T11:00:00Z"},{"id":2,"status":"queued","labels":["ubuntu-latest"]},{"id":3,"status":"in_progress","labels":["railway"]}]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/12/jobs"):
			io.WriteString(w, `{"jobs":[{"id":4,"status":"queued","labels":["railway"],"created_at":"2026-10-17T11:02:00Z"}]}`)
		default:
			t.Errorf("unexpected %s", r.URL.RequestURI())
			w.WriteHeader(404)
		}
	}}
	c := newGH(t, f)
	jobs, err := c.QueuedJobs(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].ID != 1 || jobs[1].ID != 4 || jobs[0].Repo != "acme/a" {
		t.Errorf("jobs %+v, want jobs 1 and 4 of acme/a only", jobs)
	}
	for _, r := range f.reqs {
		if strings.Contains(r, "someone") {
			t.Errorf("request %q: another owner's repository must not be read", r)
		}
	}
}

// GitHub reports a run as "pending" (not "queued") while it waits to start, for example behind a
// concurrency group, and its jobs are queued all the same: they must still be served.
func TestQueuedJobsIncludeQueuedJobsOfPendingRuns(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/installation/repositories":
			io.WriteString(w, `{"total_count":1,"repositories":[{"name":"a","owner":{"login":"acme"}}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "pending":
			io.WriteString(w, `{"workflow_runs":[{"id":21}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			io.WriteString(w, `{"workflow_runs":[]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/21/jobs"):
			io.WriteString(w, `{"jobs":[{"id":7,"status":"queued","labels":["self-hosted","railway"],"created_at":"2026-10-19T02:26:25Z"}]}`)
		default:
			t.Errorf("unexpected %s", r.URL.RequestURI())
			w.WriteHeader(404)
		}
	}}
	c := newGH(t, f)
	jobs, err := c.QueuedJobs(context.Background(), org)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 1 || jobs[0].ID != 7 {
		t.Errorf("jobs %+v, want job 7 of the pending run", jobs)
	}
}

func TestQueuedJobsOfARepoScopeLookOnlyAtThatRepo(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			io.WriteString(w, `{"workflow_runs":[]}`)
		default:
			t.Errorf("unexpected %s", r.URL.RequestURI())
		}
	}}
	c := newGH(t, f)
	if _, err := c.QueuedJobs(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.reqs {
		if strings.Contains(r, "/installation/repositories") {
			t.Errorf("request %q: a repo scope needs no repository listing", r)
		}
	}
}

func verifyRS256(pub *rsa.PublicKey, signed string, sig []byte) error {
	h := sha256.Sum256([]byte(signed))
	return rsa.VerifyPKCS1v15(pub, crypto.SHA256, h[:], sig)
}

func TestRunnersCarryTheirOnlineStatus(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"runners":[{"id":1,"name":"a","status":"offline","busy":false},{"id":2,"name":"b","status":"online","busy":false}]}`)
	}}
	rs, err := newGH(t, f).Runners(context.Background(), org)
	if err != nil || len(rs) != 2 || !rs[0].Offline || rs[1].Offline {
		t.Errorf("runners %+v err %v", rs, err)
	}
}

func TestOnlyJobsOurRunnerCanTakeAreCounted(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "queued":
			io.WriteString(w, `{"workflow_runs":[{"id":11}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			io.WriteString(w, `{"workflow_runs":[]}`)
		default:
			io.WriteString(w, `{"jobs":[
			 {"id":1,"status":"queued","labels":["self-hosted","RAILWAY"]},
			 {"id":2,"status":"queued","labels":["self-hosted","railway","linux","x64"]},
			 {"id":3,"status":"queued","labels":["self-hosted","railway","gpu"]},
			 {"id":4,"status":"queued","labels":["railway","ubuntu-latest"]}]}`)
		}
	}}
	jobs, err := newGH(t, f).QueuedJobs(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 2 || jobs[0].ID != 1 || jobs[1].ID != 2 {
		t.Errorf("jobs %+v, want 1 and 2: a job that also wants gpu would pin an idle runner it can never use; labels compare without case", jobs)
	}
}

func TestRunsAndJobsAreReadAcrossPagesAndTooManyPagesIsAnError(t *testing.T) {
	var base string
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		page := r.URL.Query().Get("page")
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "queued":
			if page == "" {
				w.Header().Set("Link", `<`+base+r.URL.Path+`?status=queued&per_page=100&page=2>; rel="next"`)
				io.WriteString(w, `{"workflow_runs":[{"id":11}]}`)
				return
			}
			io.WriteString(w, `{"workflow_runs":[{"id":12}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			io.WriteString(w, `{"workflow_runs":[]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/11/jobs"):
			if page == "" {
				w.Header().Set("Link", `<`+base+r.URL.Path+`?filter=latest&per_page=100&page=2>; rel="next"`)
				io.WriteString(w, `{"jobs":[{"id":1,"status":"queued","labels":["railway"]}]}`)
				return
			}
			io.WriteString(w, `{"jobs":[{"id":2,"status":"queued","labels":["railway"]}]}`)
		default:
			io.WriteString(w, `{"jobs":[{"id":3,"status":"queued","labels":["railway"]}]}`)
		}
	}}
	c := newGH(t, f)
	base = c.cfg.BaseURL
	jobs, err := c.QueuedJobs(context.Background(), repo)
	if err != nil || len(jobs) != 3 {
		t.Fatalf("jobs %+v err %v, want all three jobs of both pages of runs and jobs", jobs, err)
	}

	endless := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Link", `<`+base+r.URL.Path+`?page=2>; rel="next"`)
		io.WriteString(w, `{"runners":[]}`)
	}}
	c2 := newGH(t, endless)
	base = c2.cfg.BaseURL
	if _, err := c2.Runners(context.Background(), org); err == nil {
		t.Error("an endless listing must be an error, not a silently short answer")
	}
}

func TestALinkToAnotherSchemeOrHostIsNotFollowed(t *testing.T) {
	var calls int
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Link", `<https://`+r.Host+r.URL.Path+`?page=2>; rel="next"`) // https against an http test server
		io.WriteString(w, `{"runners":[{"id":1,"name":"a"}]}`)
	}}
	rs, err := newGH(t, f).Runners(context.Background(), org)
	if err != nil || len(rs) != 1 || calls != 1 {
		t.Errorf("runners %+v err %v calls %d: a next link on another scheme must not be followed", rs, err, calls)
	}
}

func TestRedirectsAreNeverFollowedSoNoCredentialTravelsWithOne(t *testing.T) {
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++ }))
	defer target.Close()
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/x", http.StatusFound)
	}}
	_, err := newGH(t, f).Runners(context.Background(), org)
	if err == nil || hits != 0 {
		t.Errorf("err %v hits %d: the redirect must not be followed", err, hits)
	}
}

func TestACallerSuppliedClientIsNotChanged(t *testing.T) {
	pemKey, _ := testKey(t)
	shared := &http.Client{}
	if _, err := New(Config{AppID: "1", PrivateKey: pemKey, Labels: []string{"l"}, HTTP: shared}); err != nil {
		t.Fatal(err)
	}
	if shared.CheckRedirect != nil {
		t.Error("New changed the client it was given (it could be http.DefaultClient)")
	}
}

func TestJITConfigRegistersTheLabelOfThePoolItServes(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{"encoded_jit_config":"E3"}`) }}
	c := newGH(t, f)
	if _, _, err := c.JITConfig(context.Background(), repo, "rp-x", "railway-pg"); err != nil {
		t.Fatal(err)
	}
	if last := f.bodies[len(f.bodies)-1]; !strings.Contains(last, `"labels":["self-hosted","linux","x64","railway-pg"]`) {
		t.Errorf("body %s: the runner carries its pool's label", last)
	}
}

func TestNewNeedsAtLeastOneLabel(t *testing.T) {
	pemKey, _ := testKey(t)
	if _, err := New(Config{AppID: "1", PrivateKey: pemKey}); err == nil {
		t.Error("a client with no label accepted: it could take no job")
	}
}

// Each job goes to the one pool whose label it asks for, in that pool's own spelling; a job that
// asks for two pool labels fits no runner (each runner has one), so no pool takes it.
func TestQueuedJobsCarryThePoolLabelEachJobAsksFor(t *testing.T) {
	f := &fake{h: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/actions/runs") && r.URL.Query().Get("status") == "queued":
			io.WriteString(w, `{"workflow_runs":[{"id":11}]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			io.WriteString(w, `{"workflow_runs":[]}`)
		case strings.HasSuffix(r.URL.Path, "/runs/11/jobs"):
			io.WriteString(w, `{"jobs":[`+
				`{"id":1,"status":"queued","labels":["self-hosted","Railway"]},`+
				`{"id":2,"status":"queued","labels":["self-hosted","linux","x64","railway-pg"]},`+
				`{"id":3,"status":"queued","labels":["railway","railway-pg"]},`+
				`{"id":4,"status":"queued","labels":["railway","railway"]},`+
				`{"id":5,"status":"queued","labels":["self-hosted","linux"]},`+
				`{"id":6,"status":"queued","labels":["railway","gpu"]}]}`)
		default:
			t.Errorf("unexpected %s", r.URL.RequestURI())
			w.WriteHeader(404)
		}
	}}
	c := newGH(t, f)
	jobs, err := c.QueuedJobs(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, j := range jobs {
		got[j.ID] = j.Label
	}
	want := map[int64]string{1: "railway", 2: "railway-pg", 4: "railway"}
	if len(got) != len(want) {
		t.Fatalf("jobs %v, want %v", got, want)
	}
	for id, l := range want {
		if got[id] != l {
			t.Errorf("job %d label %q, want %q", id, got[id], l)
		}
	}
}
