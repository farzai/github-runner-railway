package reconcile

import (
	"testing"
	"time"
)

// heldInput is a scope with queued jobs, all of them old, and n online idle runners first seen idle
// `idle` ago on services made an hour ago.
func heldInput(queued, n int, idle time.Duration) Input {
	in := Input{Queued: map[string]int{org.Key(): queued}, Old: map[string]int{org.Key(): queued}, Runners: map[string][]Runner{}}
	for i := 0; i < n; i++ {
		name := "rr-" + string(rune('a'+i))
		in.Services = append(in.Services, svc(name, org, time.Hour-time.Duration(i)*time.Minute))
		in.Runners[org.Key()] = append(in.Runners[org.Key()], Runner{ID: int64(i + 1), Name: name, IdleSince: now.Add(-idle)})
	}
	return in
}

func TestAHeldBackScopeKeepsOneSpareAndAsksForNoMore(t *testing.T) {
	p := plan(heldInput(9, 5, 3*time.Minute))
	if len(p.Reap) != 4 || len(p.Create) != 0 {
		t.Fatalf("reaps %d creates %d, want 4 and 0", len(p.Reap), len(p.Create))
	}
	if _, gone := reaped(p, "rr-e"); gone {
		t.Error("the newest runner is the one to keep")
	}
	if h, ok := p.Held[org.Key()]; !ok || h != (Hold{Spare: true}) {
		t.Errorf("hold %+v ok=%v, want one with its spare", h, ok)
	}
}

func TestASpareIdleForFiveLimitsIsReplaced(t *testing.T) {
	if p := plan(heldInput(9, 1, 10*time.Minute)); len(p.Reap) != 0 || len(p.Create) != 0 {
		t.Errorf("plan %+v at five limits, want the spare kept", p)
	}
	in := heldInput(9, 1, 10*time.Minute+time.Second)
	in.Params = params()
	in.Params.MaxRunners = 1
	p := plan(in)
	if r, gone := reaped(p, "rr-a"); !gone || r.Reason != "never got a job" || createsFor(p, org) != 1 {
		t.Errorf("plan %+v past five limits, want the spare replaced in its place", p)
	}
	// until its create goes through there is no spare, so none can count as taken
	if h := p.Held[org.Key()]; h != (Hold{}) {
		t.Errorf("hold %+v, want no spare noted", h)
	}
}

func TestASurplusRunnerAtTheIdleLimitStays(t *testing.T) {
	if p := plan(heldInput(0, 1, 2*time.Minute)); len(p.Reap) != 0 {
		t.Errorf("reaps %+v, want none until the limit has passed", p.Reap)
	}
}

func TestIdleTimeAtTheLimitIsNotPastIt(t *testing.T) {
	p := plan(heldInput(9, 5, 2*time.Minute))
	if _, held := p.Held[org.Key()]; held || len(p.Reap) != 0 || createsFor(p, org) != 4 {
		t.Errorf("plan %+v, want no hold, no reap and 4 creates for the 9 jobs 5 runners do not cover", p)
	}
}

func TestNewJobsNextToAnIdleRunnerCountInFull(t *testing.T) {
	in := heldInput(4, 1, 3*time.Minute)
	in.Old = nil
	p := plan(in)
	if _, held := p.Held[org.Key()]; held || createsFor(p, org) != 3 {
		t.Errorf("creates %d held %v, want 3 and no hold: the jobs have not waited as long as the runner", createsFor(p, org), held)
	}
	in = heldInput(6, 1, 3*time.Minute)
	in.Old[org.Key()] = 4
	if got := createsFor(plan(in), org); got != 2 {
		t.Errorf("creates %d, want 2: one runner per new job and one spare for the old", got)
	}
}

// Each step is one cycle of a held scope with 9 old jobs.
func TestTheAllowanceGrowsOnlyWhenSparesAreTakenInARow(t *testing.T) {
	busy := func(in Input) Input {
		in.Runners[org.Key()][0].Busy = true
		return in
	}
	starting := func(in Input) Input {
		in.Runners[org.Key()][0].Offline = true
		in.Services[0].CreatedAt = now.Add(-time.Second)
		return in
	}
	gone, up := heldInput(9, 0, 0), heldInput(9, 1, time.Second)
	for _, tc := range []struct {
		name    string
		in      Input
		last    Hold
		want    Hold
		creates int
	}{
		{"first spare taken", busy(heldInput(9, 1, 0)), Hold{Spare: true}, Hold{Taken: 1}, 1},
		{"second in a row", gone, Hold{Taken: 1, Spare: true}, Hold{Taken: 2}, 2},
		{"third in a row", gone, Hold{Taken: 2, Spare: true}, Hold{Taken: 3}, 4},
		{"the allowance covers the queue", gone, Hold{Taken: 5, Spare: true}, Hold{Taken: 5}, 9},
		{"no spare was there to take", gone, Hold{Taken: 1}, Hold{Taken: 1}, 1},
		{"a spare still starting", starting(heldInput(9, 1, 0)), Hold{Taken: 1}, Hold{Taken: 1, Spare: true}, 0},
		{"a spare seen idle for a moment", up, Hold{Taken: 3, Spare: true}, Hold{Taken: 3, Spare: true}, 3},
		{"a spare idle past the limit", heldInput(9, 1, 3*time.Minute), Hold{Taken: 3, Spare: true}, Hold{Spare: true}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Params = params()
			tc.in.Params.MaxCreatePerCycle, tc.in.Params.MaxRunners = 20, 20
			tc.in.Held = map[string]Hold{org.Key(): tc.last}
			p := plan(tc.in)
			if p.Held[org.Key()] != tc.want || createsFor(p, org) != tc.creates {
				t.Errorf("hold %+v creates %d, want %+v and %d", p.Held[org.Key()], createsFor(p, org), tc.want, tc.creates)
			}
		})
	}
}

func TestAnAllowanceEqualToTheQueueDoesNotGrow(t *testing.T) {
	in := heldInput(4, 0, 0)
	in.Held = map[string]Hold{org.Key(): {Taken: 3, Spare: true}} // an allowance of 4
	if h := plan(in).Held[org.Key()]; h.Taken != 3 {
		t.Errorf("hold %+v, want it to stay at 3", h)
	}
}

func TestAHoldEndsWithItsOldJobsAndAnUnreadScopeKeepsIts(t *testing.T) {
	last := map[string]Hold{org.Key(): {Taken: 1}, "repo:acme/unread": {Taken: 2, Spare: true}}
	p := plan(Input{Queued: map[string]int{org.Key(): 3}, Held: last})
	if _, held := p.Held[org.Key()]; held || createsFor(p, org) != 3 {
		t.Errorf("creates %d held %v, want 3 for the new jobs and the hold gone", createsFor(p, org), held)
	}
	if p.Held["repo:acme/unread"] != (Hold{Taken: 2, Spare: true}) {
		t.Errorf("held %v: a scope that could not be read keeps its hold", p.Held)
	}
	if len(last) != 2 {
		t.Error("Make changed its input")
	}
}

func TestOnlyARunnerThatWasMadeIsASpareOfItsHeldScope(t *testing.T) {
	p := Plan{Held: map[string]Hold{org.Key(): {Taken: 1}}}
	p.Made(repo.Key())
	if len(p.Held) != 1 || p.Held[org.Key()].Spare {
		t.Errorf("held %v after a runner for a scope with no hold, want it unchanged", p.Held)
	}
	p.Made(org.Key())
	if p.Held[org.Key()] != (Hold{Taken: 1, Spare: true}) {
		t.Errorf("held %v, want the spare noted", p.Held)
	}
}

// turnInput is a held-back scope that wants one spare next to its busy runners, listed before repo,
// which has queued jobs that nothing holds back, with room for that many more runners.
func turnInput(heldBusy, freeBusy, freeQueued, room int) Input {
	in := Input{
		Params:  params(),
		Queued:  map[string]int{org.Key(): 9, repo.Key(): freeQueued},
		Old:     map[string]int{org.Key(): 9},
		Held:    map[string]Hold{org.Key(): {}},
		Runners: map[string][]Runner{},
	}
	in.Params.MaxRunners = heldBusy + freeBusy + room
	for s, n := range map[Scope]int{org: heldBusy, repo: freeBusy} {
		for i := range n {
			name := "rr-" + s.Hash() + "-" + string(rune('a'+i))
			in.Services = append(in.Services, svc(name, s, time.Hour))
			in.Runners[s.Key()] = append(in.Runners[s.Key()], Runner{Name: name, Busy: true})
		}
	}
	return in
}

func TestAHeldBackScopeGivesUpItsTurnToAScopeWithNoMoreRunners(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		heldBusy, freeBusy, freeQueued, room int
		wantHeld, wantFree                   int
	}{
		{"fewer runners", 1, 0, 1, 1, 0, 1},
		{"as many runners", 1, 1, 1, 1, 0, 1},
		{"neither has one", 0, 0, 1, 1, 1, 0},
		{"more runners", 1, 2, 5, 1, 1, 0},
		{"nothing queued there", 1, 0, 0, 1, 1, 0},
		{"a place is left over", 1, 0, 1, 2, 1, 1},
		{"runners planned in this cycle count", 1, 0, 5, 3, 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := plan(turnInput(tc.heldBusy, tc.freeBusy, tc.freeQueued, tc.room))
			if held, free := createsFor(p, org), createsFor(p, repo); held != tc.wantHeld || free != tc.wantFree {
				t.Errorf("%d for the held-back scope and %d for the other, want %d and %d", held, free, tc.wantHeld, tc.wantFree)
			}
		})
	}
}

func TestTwoHeldBackScopesTakeTurnsAsListed(t *testing.T) {
	in := turnInput(1, 0, 9, 1)
	in.Old[repo.Key()] = 9
	in.Held[repo.Key()] = Hold{}
	if p := plan(in); createsFor(p, org) != 1 || createsFor(p, repo) != 0 {
		t.Errorf("creates %v, want the place for the first listed", p.Create)
	}
}

func TestTheFreedPlaceOfAReplacedSpareGoesToAnotherScope(t *testing.T) {
	in := turnInput(0, 0, 1, 1)
	in.Services = []Service{svc("rr-a", org, time.Hour)}
	in.Runners[org.Key()] = []Runner{{ID: 1, Name: "rr-a", IdleSince: now.Add(-11 * time.Minute)}}
	p := plan(in)
	if _, gone := reaped(p, "rr-a"); !gone || createsFor(p, org) != 0 || createsFor(p, repo) != 1 {
		t.Errorf("plan %+v, want the spare gone and its place for the other scope", p)
	}
}
