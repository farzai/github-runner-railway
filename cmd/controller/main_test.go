package main

import (
	"reflect"
	"testing"

	"github.com/farzai/github-runner-railway/internal/config"
	"github.com/farzai/github-runner-railway/internal/railway"
	"github.com/farzai/github-runner-railway/internal/reconcile"
)

// Every setting of the runner project reaches the Railway client under its own name: a different
// value in each, so two that are swapped or one that is dropped shows.
func TestRailwayConfigCarriesEverySettingOfTheRunnerProject(t *testing.T) {
	got := railwayConfig(config.Config{
		RailwayToken: "tok", RailwayProject: "project", RailwayEnv: "env",
		Pools:          []reconcile.Pool{{Prefix: "rr-"}, {Prefix: "rp-"}},
		RunnerMemoryGB: 4, RunnerVCPUs: 2,
	})
	want := railway.Config{Token: "tok", ProjectID: "project", EnvironmentID: "env",
		Prefixes: []string{"rr-", "rp-"}, MemoryGB: 4, VCPUs: 2}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("railway config %+v, want %+v", got, want)
	}
}
