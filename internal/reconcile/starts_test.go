package reconcile

import (
	"testing"
	"time"
)

// What a cycle shows of whether a service's runner ever came online. Offline runners are the
// ones GitHub registered with their JIT config and that have not connected.
func TestThePlanTellsWhichRunnersCameOnlineAndWhichEndedFirst(t *testing.T) {
	const (
		online  = "online"
		ended   = "ended first"
		neither = "neither"
	)
	offline, idle, busy := &Runner{Offline: true}, &Runner{}, &Runner{Busy: true}
	for _, tc := range []struct {
		name   string
		age    time.Duration
		exited bool
		runner *Runner // nil: GitHub does not list it
		want   string
	}{
		{"starting", 30 * time.Second, false, offline, neither},
		{"starting, at the end of the grace", 3 * time.Minute, false, offline, neither},
		{"offline past the grace", 3*time.Minute + time.Second, false, offline, ended},
		{"container ended, never connected", 30 * time.Second, true, offline, ended},
		{"idle", 30 * time.Second, false, idle, online},
		{"busy", 30 * time.Second, false, busy, online},
		{"container killed during its job", time.Hour, true, &Runner{Offline: true, Busy: true}, online},
		{"not listed yet", RegisterLag, false, nil, neither},
		{"ended and not listed yet", RegisterLag, true, nil, neither},
		{"job done, runner gone", RegisterLag + time.Second, false, nil, online},
		{"job done, container ended", RegisterLag + time.Second, true, nil, online},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sv := svc("rr-s", repo, tc.age)
			sv.Exited = tc.exited
			rs := []Runner{{Name: "rr-other"}}
			if tc.runner != nil {
				r := *tc.runner
				r.Name = sv.Name
				rs = append(rs, r)
			}
			p := plan(Input{Services: []Service{sv}, Runners: map[string][]Runner{repo.Key(): rs}})
			got := neither
			switch {
			case len(p.Online) == 1 && len(p.EndedFirst) == 0 && p.Online[0] == sv:
				got = online
			case len(p.EndedFirst) == 1 && len(p.Online) == 0 && p.EndedFirst[0] == sv:
				got = ended
			case len(p.Online)+len(p.EndedFirst) != 0:
				t.Fatalf("online %v ended first %v", p.Online, p.EndedFirst)
			}
			if got != tc.want {
				t.Errorf("%s, want %s", got, tc.want)
			}
		})
	}
}

// Nothing is known of the runner of a scope that is no longer configured.
func TestAServiceOfAnUnknownScopeTellsNothingOfItsStart(t *testing.T) {
	sv := svc("rr-s", Scope{Kind: "repo", Owner: "acme", Repo: "gone"}, time.Hour)
	sv.Exited = true
	p := plan(Input{Services: []Service{sv}})
	if len(p.Online)+len(p.EndedFirst) != 0 {
		t.Errorf("online %v ended first %v, want neither", p.Online, p.EndedFirst)
	}
}

// GitHub keeps the runner of a container that ended before it connected, offline, until something removes
// it. A busy one is never named for removal, and one that came online is not what this is about.
func TestAnEndedContainerTakesItsRunnerWithItOnlyWhenThatNeverConnected(t *testing.T) {
	for _, tc := range []struct {
		name   string
		runner *Runner // nil: GitHub does not list it
		want   int64
	}{
		{"offline", &Runner{ID: 7, Offline: true}, 7},
		{"busy and offline", &Runner{ID: 7, Offline: true, Busy: true}, 0},
		{"busy", &Runner{ID: 7, Busy: true}, 0},
		{"online", &Runner{ID: 7}, 0},
		{"not listed", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sv := svc("rr-s", repo, 30*time.Second)
			sv.Exited = true
			rs := []Runner{{ID: 9, Name: "rr-other", Offline: true}}
			if tc.runner != nil {
				r := *tc.runner
				r.Name = sv.Name
				rs = append(rs, r)
			}
			p := plan(Input{Services: []Service{sv}, Runners: map[string][]Runner{repo.Key(): rs}})
			if want := (Reap{Service: sv, Scope: repo.Key(), RunnerID: tc.want, Reason: "container ended"}); len(p.Reap) != 1 || p.Reap[0] != want {
				t.Errorf("reap %+v, want %+v", p.Reap, want)
			}
		})
	}
}
