package railway

import (
	"context"
	"strings"
	"testing"
)

// limitsServer is a Railway that creates svc-9 and answers every other call with limits, the
// answer to serviceInstanceLimitsUpdate.
func limitsServer(t *testing.T, memoryGB, vCPUs float64, limits string) (*Client, *[]call) {
	t.Helper()
	cfg := Config{Token: "tok-secret", ProjectID: "P", EnvironmentID: "E", Prefixes: []string{"rr-"}, MemoryGB: memoryGB, VCPUs: vCPUs}
	c, calls, _ := serverWith(t, cfg, func(c call) string {
		switch {
		case strings.Contains(c.Query, "serviceCreate"):
			return `{"data":{"serviceCreate":{"id":"svc-9","name":"n"}}}`
		case strings.Contains(c.Query, "serviceInstanceLimitsUpdate"):
			return limits
		case strings.Contains(c.Query, "serviceDelete"):
			return `{"data":{"serviceDelete":true}}`
		}
		return `{"data":{"ok":true}}`
	})
	return c, calls
}

func queries(calls []call) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		switch {
		case strings.Contains(c.Query, "serviceCreate"):
			out[i] = "create"
		case strings.Contains(c.Query, "serviceInstanceLimitsUpdate"):
			out[i] = "limits"
		case strings.Contains(c.Query, "serviceInstanceUpdate"):
			out[i] = "configure"
		case strings.Contains(c.Query, "serviceInstanceDeployV2"):
			out[i] = "deploy"
		case strings.Contains(c.Query, "serviceDelete"):
			out[i] = "delete"
		default:
			out[i] = c.Query
		}
	}
	return out
}

// With both limits set, they are applied to the new service before its first deploy.
func TestCreateAppliesTheLimitsBeforeTheFirstDeploy(t *testing.T) {
	c, calls := limitsServer(t, 4, 2, `{"data":{"serviceInstanceLimitsUpdate":true}}`)
	id, err := c.Create(context.Background(), pool, "n", nil)
	if err != nil || id != "svc-9" {
		t.Fatalf("id %q err %v", id, err)
	}
	if got := strings.Join(queries(*calls), ","); got != "create,configure,limits,deploy" {
		t.Fatalf("calls %s, want create,configure,limits,deploy", got)
	}
	in := (*calls)[2].Vars["i"].(map[string]any)
	if in["serviceId"] != "svc-9" || in["environmentId"] != "E" || in["memoryGB"] != float64(4) || in["vCPUs"] != float64(2) || len(in) != 4 {
		t.Errorf("limits input %+v, want svc-9 in E with 4 GB and 2 vCPUs", in)
	}
}

// A limit that is not set is left out of the input, so Railway keeps its own value for it.
func TestCreateSendsOnlyTheLimitsThatAreSet(t *testing.T) {
	for _, tc := range []struct {
		name          string
		memory, vcpus float64
		sent, absent  string
		value         float64
	}{
		{"memory only", 0.5, 0, "memoryGB", "vCPUs", 0.5},
		{"vCPUs only", 0, 0.5, "vCPUs", "memoryGB", 0.5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := limitsServer(t, tc.memory, tc.vcpus, `{"data":{"serviceInstanceLimitsUpdate":true}}`)
			if _, err := c.Create(context.Background(), pool, "n", nil); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(queries(*calls), ","); got != "create,configure,limits,deploy" {
				t.Fatalf("calls %s, want create,configure,limits,deploy", got)
			}
			in := (*calls)[2].Vars["i"].(map[string]any)
			if _, ok := in[tc.absent]; ok || in[tc.sent] != tc.value {
				t.Errorf("limits input %+v, want only %s=%g", in, tc.sent, tc.value)
			}
		})
	}
}

// Without limits, a service is made exactly as before: no limits call at all.
func TestCreateWithoutLimitsSendsNoLimitsCall(t *testing.T) {
	c, calls := limitsServer(t, 0, 0, `{"errors":[{"message":"must not be called"}]}`)
	if _, err := c.Create(context.Background(), pool, "n", nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(queries(*calls), ","); got != "create,configure,deploy" {
		t.Errorf("calls %s, want create,configure,deploy", got)
	}
}

// A runner never starts without the limits it was asked to have: when Railway refuses them, or
// answers false, the service is deleted and never deployed, and Create fails.
func TestRefusedLimitsDeleteTheServiceAndDeployNothing(t *testing.T) {
	for _, tc := range []struct{ name, answer, want string }{
		{"error", `{"errors":[{"message":"memoryGB above the plan limit"}]}`, "memoryGB above the plan limit"},
		{"false", `{"data":{"serviceInstanceLimitsUpdate":false}}`, "limits"},
		{"null", `{"data":{"serviceInstanceLimitsUpdate":null}}`, "limits"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := limitsServer(t, 64, 0, tc.answer)
			id, err := c.Create(context.Background(), pool, "n", nil)
			if err == nil || id != "" || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("id %q err %v, want no id and an error about %q", id, err, tc.want)
			}
			if got := strings.Join(queries(*calls), ","); got != "create,configure,limits,delete" {
				t.Errorf("calls %s, want create,configure,limits,delete", got)
			}
			if del := (*calls)[3].Vars; del["i"] != "svc-9" || del["e"] != "E" {
				t.Errorf("delete vars %+v, want svc-9 in E", del)
			}
		})
	}
}
