package controller

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farzai/github-runner-railway/internal/ghapp"
	"github.com/farzai/github-runner-railway/internal/reconcile"
)

// runnerService is a service of repo made age ago, in the pool of that prefix.
func runnerService(prefix, id string, age time.Duration, exited bool) reconcile.Service {
	return reconcile.Service{ID: id, Name: prefix + repo.Hash() + "-" + id, ScopeHash: repo.Hash(), CreatedAt: now.Add(-age), Exited: exited}
}

// starts is a controller of two pools, alerting at three, whose GitHub and Railway a test sets by hand.
type starts struct {
	t      *testing.T
	gh     *fakeGH
	rw     *fakeRW
	c      *Controller
	alerts []string
	nextID int64
}

func newStarts(t *testing.T) *starts {
	s := &starts{t: t, gh: &fakeGH{runners: map[string][]reconcile.Runner{}}, rw: &fakeRW{}}
	s.c = newPooled(s.gh, s.rw, basePool(), pgPool())
	s.c.cfg.Alert = func(m string) { s.alerts = append(s.alerts, m) }
	return s
}

// add lists a service and its registered runner.
func (s *starts) add(sv reconcile.Service, r reconcile.Runner) {
	s.nextID++
	r.ID, r.Name = s.nextID, sv.Name
	s.rw.services = append(s.rw.services, sv)
	s.gh.runners[repo.Key()] = append(s.gh.runners[repo.Key()], r)
}

// dud lists a service whose container ended while its runner was still offline.
func (s *starts) dud(prefix string, age time.Duration) {
	s.add(runnerService(prefix, fmt.Sprintf("%06x", int(age/time.Second)), age, true), reconcile.Runner{Offline: true})
}

// cycle runs one cycle, after which every ended service is gone, as Railway's would be.
func (s *starts) cycle() {
	_ = s.c.Cycle(context.Background())
	s.rw.services = slices.DeleteFunc(s.rw.services, func(sv reconcile.Service) bool { return sv.Exited })
}

func (s *starts) want(n int, last string) {
	s.t.Helper()
	if len(s.alerts) != n || n > 0 && !strings.Contains(s.alerts[n-1], last) {
		s.t.Fatalf("alerts %q, want %d, the last with %q", s.alerts, n, last)
	}
}

// A cap the runner cannot start under, or a broken image, fails no cycle: each service ends and the
// next is made. Three in a row raise one alert that names the pool and the newest service, and one
// message follows when a newer runner comes online.
func TestRunnersThatNeverComeOnlineRaiseOneAlertThenRecover(t *testing.T) {
	s := newStarts(t)
	for i, age := range []time.Duration{50, 40, 30, 20} {
		s.dud("rr-", age*time.Second)
		s.cycle()
		if i == 1 {
			s.want(0, "")
		}
	}
	s.want(1, "3 railway runner services in a row ended before their runner came online, the newest rr-"+repo.Hash()+"-00001e")
	if st := s.c.Status(); st.LastError != "" {
		t.Errorf("last error %q: no cycle failed", st.LastError)
	}
	s.add(runnerService("rr-", "a1", 10*time.Second, false), reconcile.Runner{Busy: true})
	s.cycle()
	s.cycle()
	s.want(2, "railway runners come online again")
}

// A job that runs for hours on a runner made before a bad cap shows nothing about the cap, so it
// neither hides the alert nor ends it.
func TestARunnerOlderThanTheFailedStartsDoesNotHideThem(t *testing.T) {
	s := newStarts(t)
	s.add(runnerService("rr-", "a1", time.Hour, false), reconcile.Runner{Busy: true})
	for _, age := range []time.Duration{50, 40, 30, 20} {
		s.dud("rr-", age*time.Second)
		s.cycle()
	}
	s.want(1, "in a row ended")
}

// A runner that comes online between two failed starts ends the row.
func TestANewerRunnerThatCameOnlineStartsTheCountAgain(t *testing.T) {
	s := newStarts(t)
	s.dud("rr-", 50*time.Second)
	s.dud("rr-", 45*time.Second)
	s.cycle()
	s.add(runnerService("rr-", "a1", 40*time.Second, false), reconcile.Runner{})
	s.cycle()
	s.dud("rr-", 30*time.Second)
	s.dud("rr-", 20*time.Second)
	s.cycle()
	s.want(0, "")
	s.dud("rr-", 10*time.Second)
	s.cycle()
	s.want(1, "3 railway runner services")
}

// A service whose removal fails is listed again each cycle, while its runner may be gone from GitHub: the
// controller removes the runner of one that used up its startup grace before it removes the service. It is
// still one failed start, and never a runner that did its job.
func TestAFailedStartIsCountedOnceWhileItsServiceCannotBeRemoved(t *testing.T) {
	for name, sv := range map[string]reconcile.Service{
		"container ended":        runnerService("rr-", "a1", 2*time.Minute, true),
		"past the startup grace": runnerService("rr-", "a1", 4*time.Minute, false),
	} {
		t.Run(name, func(t *testing.T) {
			s := newStarts(t)
			s.c.cfg.FailAlertAfter = 2
			s.rw.deleteErr = errTest
			s.add(sv, reconcile.Runner{Offline: true})
			for i := 0; i < 3; i++ {
				_ = s.c.Cycle(context.Background())
			}
			if n := s.rowAlerts(); n != 0 {
				t.Fatalf("alerts %q: one service counted more than once", s.alerts)
			}
			s.gh.runners = map[string][]reconcile.Runner{}
			_ = s.c.Cycle(context.Background())
			s.add(runnerService("rr-", "a2", time.Minute, true), reconcile.Runner{Offline: true})
			_ = s.c.Cycle(context.Background())
			if n := s.rowAlerts(); n != 1 {
				t.Errorf("alerts %q: the first failed start was forgotten when its runner left GitHub", s.alerts)
			}
		})
	}
}

// rowAlerts counts the alerts about failed starts; a failed removal raises others.
func (s *starts) rowAlerts() int {
	n := 0
	for _, a := range s.alerts {
		if strings.Contains(a, "in a row ended") {
			n++
		}
	}
	return n
}

// A create that fails has its runner removed, and its service can stay behind when Railway does not
// delete it either. A service with no runner then looks like one whose job is done; it is not.
func TestALeftoverOfAFailedCreateIsNotARunnerThatCameOnline(t *testing.T) {
	s := newStarts(t)
	s.dud("rr-", 5*time.Minute)
	s.dud("rr-", 4*time.Minute)
	s.gh.jobs = map[string][]ghapp.Job{repo.Key(): {job(1, "railway", now)}}
	s.rw.createErr = errTest
	s.cycle()
	_, name, _ := strings.Cut(s.gh.jit[0], " ")
	s.gh.jobs, s.rw.createErr = nil, nil
	s.rw.services = []reconcile.Service{{ID: "left", Name: name, ScopeHash: repo.Hash(), CreatedAt: now.Add(-2 * time.Minute)}}
	s.cycle()
	if len(s.rw.deleted) != 3 {
		t.Fatalf("deleted %v, want the two failed starts and the leftover", s.rw.deleted)
	}
	s.rw.services = nil
	s.dud("rr-", time.Minute)
	s.cycle()
	s.want(1, "3 railway runner services in a row ended")
}

// Only names that are still listed are remembered, and no more failed starts than the alert needs, so a
// pool that is broken for weeks does not grow the controller.
func TestFailedStartsDoNotPileUpInMemory(t *testing.T) {
	s := newStarts(t)
	for age := 500; age > 0; age -= 10 {
		s.dud("rr-", time.Duration(age)*time.Second)
		s.cycle()
	}
	s.cycle()
	if row := s.c.starts["rr-"].failed; len(row) != 3 || len(s.c.spent) != 0 {
		t.Errorf("%d failed starts and %d names kept, want 3 and 0", len(row), len(s.c.spent))
	}
	s.want(1, "3 railway runner services")
}

// Each pool has its own image, so its own row: two failed starts in each of two pools are no alert,
// and a runner of one pool that comes online does not clear the other's.
func TestFailedStartsAreCountedPerPool(t *testing.T) {
	s := newStarts(t)
	s.dud("rr-", 50*time.Second)
	s.dud("rp-", 49*time.Second)
	s.dud("rr-", 40*time.Second)
	s.dud("rp-", 39*time.Second)
	s.cycle()
	s.want(0, "")
	s.add(runnerService("rr-", "a1", 30*time.Second, false), reconcile.Runner{})
	s.dud("rp-", 20*time.Second)
	s.cycle()
	s.want(1, "3 railway-pg runner services")
}

// The issue's hour with one queued job: every service ends before its runner comes online and the
// next takes its place. It used to be 31 services without a word; now one alert tells of it.
func TestAnHourOfRunnersThatCannotStartIsAlertedOnce(t *testing.T) {
	s := newStarts(t)
	s.gh.jobs = map[string][]ghapp.Job{repo.Key(): {job(1, "railway", now)}}
	for at := now; at.Before(now.Add(time.Hour)); at = at.Add(2 * time.Minute) {
		s.c.now = func() time.Time { return at }
		if err := s.c.Cycle(context.Background()); err != nil {
			t.Fatal(err)
		}
		made := s.rw.created[len(s.rw.created)-1]
		s.rw.services = []reconcile.Service{{ID: made, Name: made, ScopeHash: repo.Hash(), CreatedAt: at, Exited: true}}
		s.gh.runners[repo.Key()] = []reconcile.Runner{{ID: 1, Name: made, Offline: true}}
	}
	s.want(1, "in a row ended")
}
