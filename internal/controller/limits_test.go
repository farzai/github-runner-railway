package controller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/farzai/github-runner-railway/internal/ghapp"
	"github.com/farzai/github-runner-railway/internal/railway"
)

// twoBusyPools is a GitHub with two queued jobs for each of two pools.
func twoBusyPools() *fakeGH {
	return &fakeGH{jobs: map[string][]ghapp.Job{repo.Key(): {
		job(1, "railway", now), job(2, "railway", now), job(3, "railway-pg", now), job(4, "railway-pg", now),
	}}}
}

// A limit Railway refuses is refused for every runner of every pool, so the first refusal ends the
// creating for this cycle. The next cycle tries again, and serves everything once the limit is taken.
func TestARefusedLimitStopsEveryPoolsCreatesUntilTheNextCycle(t *testing.T) {
	gh := twoBusyPools()
	rw := &fakeRW{createErr: fmt.Errorf("%w: railway: Not Authorized", railway.ErrLimits)}
	c := newPooled(gh, rw, basePool(), pgPool())
	for i := 1; i <= 2; i++ {
		err := c.Cycle(context.Background())
		if !errors.Is(err, railway.ErrLimits) || strings.Count(err.Error(), "create service") != 1 {
			t.Fatalf("cycle %d: err %v, want the one refused create", i, err)
		}
		if len(gh.jit) != i {
			t.Fatalf("after %d cycles %d creates were tried (%v), want one a cycle", i, len(gh.jit), gh.jit)
		}
	}
	rw.createErr = nil
	if err := c.Cycle(context.Background()); err != nil || len(rw.created) != 4 {
		t.Errorf("err %v created %v, want all four once the limit is accepted", err, rw.created)
	}
}

// Any other failed create says nothing about the next one: the cycle goes on trying.
func TestAnotherCreateErrorDoesNotStopTheRest(t *testing.T) {
	gh := twoBusyPools()
	_ = newPooled(gh, &fakeRW{createErr: errTest}, basePool(), pgPool()).Cycle(context.Background())
	if len(gh.jit) != 4 {
		t.Errorf("%d creates tried, want all 4", len(gh.jit))
	}
}

// A refused limit stops creates only: a pool after it still has its finished services removed and
// its late jobs alerted.
func TestARefusedLimitDoesNotStopReapsOrLateJobAlerts(t *testing.T) {
	gh := twoBusyPools()
	gh.jobs[repo.Key()][2].CreatedAt = now.Add(-10 * time.Minute)
	rw := &fakeRW{createErr: railway.ErrLimits}
	rw.services = append(rw.services, runnerService("rp-", "aaaaaa", time.Hour, true))
	var alerts []string
	c := newPooled(gh, rw, basePool(), pgPool())
	c.cfg.Alert = func(m string) { alerts = append(alerts, m) }
	_ = c.Cycle(context.Background())
	if len(rw.deleted) != 1 || len(alerts) != 1 || !strings.HasPrefix(alerts[0], "job 3 ") {
		t.Errorf("deleted %v alerts %v, want the ended pg service removed and job 3 alerted", rw.deleted, alerts)
	}
}
