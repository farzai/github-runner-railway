package config

import (
	"strings"
	"testing"
)

// RUNNER_MEMORY_GB and RUNNER_VCPUS cap each runner service. Unset (0) keeps today's services,
// which have no limits of their own.
func TestTheRunnerLimitsAreOptional(t *testing.T) {
	c, err := Load(env(base()))
	if err != nil || c.RunnerMemoryGB != 0 || c.RunnerVCPUs != 0 {
		t.Fatalf("defaults memory %g vCPUs %g err %v, want both unset", c.RunnerMemoryGB, c.RunnerVCPUs, err)
	}
	if s := c.String(); !strings.Contains(s, "memory_gb=unset vcpus=unset") {
		t.Errorf("String() %q should show unset limits as unset, not as 0", s)
	}
	m := base()
	m["RUNNER_MEMORY_GB"] = " 4 "
	m["RUNNER_VCPUS"] = "0.25"
	c, err = Load(env(m))
	if err != nil || c.RunnerMemoryGB != 4 || c.RunnerVCPUs != 0.25 {
		t.Fatalf("memory %g vCPUs %g err %v, want 4 and 0.25", c.RunnerMemoryGB, c.RunnerVCPUs, err)
	}
	if s := c.String(); !strings.Contains(s, "memory_gb=4 ") || !strings.Contains(s, "vcpus=0.25 ") {
		t.Errorf("String() %q should show the limits so a startup log shows the runners' size", s)
	}
}

// A limit that is not a positive number stops the controller at start, naming the variable,
// rather than creating runners Railway would refuse or kill.
func TestARunnerLimitThatIsNotAPositiveNumberIsRefused(t *testing.T) {
	for _, name := range []string{"RUNNER_MEMORY_GB", "RUNNER_VCPUS"} {
		for _, bad := range []string{"0", "-1", "abc", "4GB", "NaN", "Inf", "+Inf", "1e400"} {
			m := base()
			m[name] = bad
			if _, err := Load(env(m)); err == nil || !strings.Contains(err.Error(), name) {
				t.Errorf("%s=%q: err %v, want a %s error", name, bad, err, name)
			}
		}
	}
}
