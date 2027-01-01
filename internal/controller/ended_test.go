package controller

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/farzai/github-runner-railway/internal/ghapp"
	"github.com/farzai/github-runner-railway/internal/reconcile"
)

// Each runner whose container ended before it connected stayed registered and offline, about 30 an
// hour for one queued job.
func TestTheRunnerOfAContainerThatEndedBeforeItConnectedIsRemovedToo(t *testing.T) {
	s := newStarts(t)
	s.dud("rr-", 30*time.Second)
	if err := s.c.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(s.gh.deleted, []int64{1}) || len(s.rw.deleted) != 1 {
		t.Errorf("runners deleted %v, services deleted %v, want runner 1 and its service", s.gh.deleted, s.rw.deleted)
	}
}

// GitHub refuses to remove a runner that turned busy after it was listed: no error, and nothing goes.
func TestARunnerThatTurnedBusyIsKeptThoughItsContainerEnded(t *testing.T) {
	s := newStarts(t)
	s.dud("rr-", 30*time.Second)
	s.gh.busy = map[int64]bool{1: true}
	if err := s.c.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(s.gh.deleted)+len(s.rw.deleted) != 0 {
		t.Errorf("runners deleted %v, services deleted %v, want none", s.gh.deleted, s.rw.deleted)
	}
}

// When GitHub does not remove the runner, the service stays as the only way back to it: the cycle fails,
// the next ones try both again, and it is one failed start however often that happens.
func TestARunnerThatCannotBeRemovedIsTriedAgainAndCountedOnce(t *testing.T) {
	s := newStarts(t)
	s.c.cfg.FailAlertAfter = 2
	s.gh.delErr = errTest
	s.dud("rr-", 50*time.Second)
	for i := 0; i < 3; i++ {
		if err := s.c.Cycle(context.Background()); !errors.Is(err, errTest) {
			t.Fatalf("err %v, want the failed removal", err)
		}
	}
	if len(s.rw.deleted) != 0 {
		t.Fatalf("services deleted %v: nothing leads to the runner any more", s.rw.deleted)
	}
	if n := s.rowAlerts(); n != 0 {
		t.Fatalf("alerts %q: one service counted more than once", s.alerts)
	}
	s.gh.delErr = nil
	s.cycle()
	if !slices.Equal(s.gh.deleted, []int64{1}) || len(s.rw.deleted) != 1 {
		t.Errorf("runners deleted %v, services deleted %v, want both removed by the next good cycle", s.gh.deleted, s.rw.deleted)
	}
	s.gh.runners = map[string][]reconcile.Runner{}
	s.dud("rr-", 20*time.Second)
	s.cycle()
	if n := s.rowAlerts(); n != 1 {
		t.Errorf("alerts %q: the first failed start was forgotten", s.alerts)
	}
}

// A container that ended runs nothing, nor does one whose runner GitHub no longer lists, so neither holds a
// place while a removal fails: the queued job gets its runner even with the pool otherwise full.
func TestAServiceThatRunsNothingHoldsNoPlaceWhileItCannotBeRemoved(t *testing.T) {
	for name, fail := range map[string]func(*starts){
		"runner not removed":  func(s *starts) { s.gh.delErr = errTest },
		"runner turned busy":  func(s *starts) { s.gh.busy = map[int64]bool{1: true} },
		"service not removed": func(s *starts) { s.rw.deleteErr = errTest },
		"runner gone, service not removed": func(s *starts) {
			s.gh.runners = nil
			s.rw.services = []reconcile.Service{runnerService("rr-", "a1", 2*time.Minute, false)}
			s.rw.deleteErr = errTest
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStarts(t)
			s.c.cfg.Pools[0].MaxRunners = 1
			s.dud("rr-", 30*time.Second)
			s.gh.jobs = map[string][]ghapp.Job{repo.Key(): {job(1, "railway", now)}}
			fail(s)
			_ = s.c.Cycle(context.Background())
			if len(s.rw.created) != 1 {
				t.Errorf("created %v, want 1", s.rw.created)
			}
		})
	}
}
