package controller

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/farzai/github-runner-railway/internal/ghapp"
	"github.com/farzai/github-runner-railway/internal/reconcile"
)

// simJob is one job of the simulated GitHub.
type simJob struct {
	id       int64
	scope    reconcile.Scope
	matrix   string // jobs of one matrix share a name; empty is a job nothing holds back
	created  time.Time
	length   time.Duration
	runner   string // the runner it runs on; empty while queued
	started  time.Time
	finished bool
}

// simRunner is one runner service of the simulated Railway, registered from the start and online
// once its container is up.
type simRunner struct {
	svc    reconcile.Service
	scope  reconcile.Scope
	id     int64
	online time.Time
	job    *simJob
	dud    bool // online, but GitHub never gives it a job
}

// sim is GitHub and Railway with a clock: runners start, take the jobs max-parallel lets through and
// go when their job ends. Like GitHub, it lists the jobs max-parallel holds back as queued.
type sim struct {
	t           *testing.T
	at          time.Time
	poll        time.Duration // the time between two cycles
	startup     time.Duration
	handout     time.Duration // how long GitHub takes to give a runner that came online its first job
	duds        int           // the first so many runners made are duds
	maxParallel map[string]int
	jobs        []*simJob
	runners     []*simRunner
	created     map[string]int // scope key -> services made
	idleReaped  map[string]int // scope key -> services removed while their runner had no job
	nextID      int64
}

func newSim(t *testing.T) *sim {
	return &sim{t: t, at: now, poll: 30 * time.Second, startup: 40 * time.Second, maxParallel: map[string]int{}, created: map[string]int{}, idleReaped: map[string]int{}}
}

func (s *sim) queue(sc reconcile.Scope, matrix string, n int, length time.Duration) {
	for i := 0; i < n; i++ {
		s.nextID++
		s.jobs = append(s.jobs, &simJob{id: s.nextID, scope: sc, matrix: matrix, created: s.at, length: length})
	}
}

func (s *sim) running(sc reconcile.Scope, matrix string) int {
	n := 0
	for _, j := range s.jobs {
		if j.scope == sc && j.matrix == matrix && j.runner != "" && !j.finished {
			n++
		}
	}
	return n
}

func (s *sim) unfinished(sc reconcile.Scope) int {
	n := 0
	for _, j := range s.jobs {
		if j.scope == sc && !j.finished {
			n++
		}
	}
	return n
}

// next is the first queued job of the scope that GitHub would hand out now.
func (s *sim) next(sc reconcile.Scope) *simJob {
	for _, j := range s.jobs {
		limit, limited := s.maxParallel[j.matrix]
		if j.scope == sc && j.runner == "" && (!limited || s.running(sc, j.matrix) < limit) {
			return j
		}
	}
	return nil
}

// tick moves the clock one second: jobs end and take their runner with them, idle runners take jobs.
func (s *sim) tick() {
	s.at = s.at.Add(time.Second)
	var left []*simRunner
	for _, r := range s.runners {
		if r.job != nil && !s.at.Before(r.job.started.Add(r.job.length)) {
			r.job.finished = true
			continue
		}
		left = append(left, r)
	}
	s.runners = left
	for _, r := range s.runners {
		if r.job != nil || r.dud || s.at.Before(r.online.Add(s.handout)) {
			continue
		}
		if j := s.next(r.scope); j != nil {
			j.runner, j.started, r.job = r.svc.Name, s.at, j
		}
	}
}

func (s *sim) QueuedJobs(_ context.Context, sc reconcile.Scope) ([]ghapp.Job, error) {
	var out []ghapp.Job
	for _, j := range s.jobs {
		if j.scope == sc && j.runner == "" {
			out = append(out, ghapp.Job{ID: j.id, Repo: sc.Owner + "/" + sc.Repo, Label: "railway", CreatedAt: j.created})
		}
	}
	return out, nil
}

func (s *sim) Runners(_ context.Context, sc reconcile.Scope) ([]reconcile.Runner, error) {
	var out []reconcile.Runner
	for _, r := range s.runners {
		if r.scope == sc {
			out = append(out, reconcile.Runner{ID: r.id, Name: r.svc.Name, Busy: r.job != nil, Offline: s.at.Before(r.online)})
		}
	}
	return out, nil
}

func (s *sim) JITConfig(_ context.Context, sc reconcile.Scope, name, _ string) (string, int64, error) {
	s.nextID++
	s.duds--
	s.runners = append(s.runners, &simRunner{scope: sc, dud: s.duds >= 0, id: s.nextID, online: s.at.Add(s.startup),
		svc: reconcile.Service{ID: "id-" + name, Name: name, ScopeHash: sc.Hash(), CreatedAt: s.at}})
	s.created[sc.Key()]++
	return "JIT", s.nextID, nil
}

func (s *sim) DeleteRunner(_ context.Context, _ reconcile.Scope, id int64) error {
	for _, r := range s.runners {
		if r.id == id && r.job != nil {
			s.t.Errorf("at %s the controller tried to remove busy runner %s", s.at.Sub(now), r.svc.Name)
			return ghapp.ErrBusy
		}
	}
	return nil
}

func (s *sim) List(context.Context) ([]reconcile.Service, error) {
	var out []reconcile.Service
	for _, r := range s.runners {
		out = append(out, r.svc)
	}
	return out, nil
}

func (s *sim) Create(_ context.Context, _ reconcile.Pool, name string, _ map[string]string) (string, error) {
	return "id-" + name, nil // the runner came with its JIT config
}

func (s *sim) Delete(_ context.Context, id string) error {
	var left []*simRunner
	for _, r := range s.runners {
		if r.svc.ID != id {
			left = append(left, r)
			continue
		}
		s.idleReaped[r.scope.Key()]++
	}
	s.runners = left
	return nil
}

func (s *sim) controller() *Controller { return s.controllerFor(repo, other) }

// controllerFor is a controller with one pool of 8 places for the scopes, in that order.
func (s *sim) controllerFor(scopes ...reconcile.Scope) *Controller {
	c := New(Config{
		Pools:             []reconcile.Pool{{Label: "railway", Image: "img", Prefix: "rr-", MaxRunners: 8, Scopes: scopes}},
		MaxCreatePerCycle: 4,
		StartupGrace:      5 * time.Minute, IdleTTL: 2 * time.Minute, MaxAge: 6 * time.Hour, AlertAfter: 6 * time.Hour,
		Log: slog.New(slog.DiscardHandler),
	}, s, s)
	c.now = func() time.Time { return s.at }
	return c
}

// run runs a cycle and then a poll's worth of time, until done or the deadline; it reports whether done.
func (s *sim) run(c *Controller, limit time.Duration, done func() bool) bool {
	s.t.Helper()
	for end := s.at.Add(limit); s.at.Before(end); {
		if err := c.Cycle(context.Background()); err != nil {
			s.t.Fatal(err)
		}
		if len(s.runners) > 8 {
			s.t.Fatalf("%d services at %s, over MAX_RUNNERS 8", len(s.runners), s.at.Sub(now))
		}
		if done() {
			return true
		}
		for i := time.Duration(0); i < s.poll; i += time.Second {
			s.tick()
		}
	}
	return false
}

func never() bool { return false }

// Issue #69: a matrix of 12 with max-parallel 3 filled all 8 places, 3 busy and 5 idle, and a job in
// another repository got no runner.
func TestAMatrixHeldBackByMaxParallelLetsAnotherScopeInAfterTheIdleLimit(t *testing.T) {
	s := newSim(t)
	s.maxParallel["m"] = 3
	s.queue(repo, "m", 12, 10*time.Minute)
	c := s.controller()
	s.run(c, 90*time.Second, never)
	if len(s.runners) != 8 || s.running(repo, "m") != 3 {
		t.Fatalf("%d services, %d jobs running: want the pool full with 3 busy before the limit", len(s.runners), s.running(repo, "m"))
	}
	s.queue(other, "", 1, 20*time.Second)
	// the last runners come online 70 s in and are seen at 90 s, so the limit passes for all by 240 s
	if !s.run(c, 3*time.Minute, func() bool { return s.created[other.Key()] == 1 }) {
		t.Fatal("the other scope got no runner within a cycle of the idle limit")
	}
	if !s.run(c, 2*time.Minute, func() bool { return s.unfinished(other) == 0 }) {
		t.Error("the other scope's job did not run")
	}
	if s.running(repo, "m") != 3 {
		t.Errorf("%d matrix jobs running, want 3 untouched", s.running(repo, "m"))
	}
}

func TestThePoolDoesNotMakeAndRemoveRunnersInTurnWhileAMatrixRuns(t *testing.T) {
	for _, poll := range []time.Duration{20 * time.Second, 30 * time.Second, 2 * time.Minute} {
		for _, length := range []time.Duration{3 * time.Minute, 7 * time.Minute, 20 * time.Minute} {
			t.Run("poll "+poll.String()+" jobs "+length.String(), func(t *testing.T) {
				s := newSim(t)
				s.poll = poll
				s.maxParallel["m"] = 3
				s.queue(repo, "m", 12, length)
				if !s.run(s.controller(), 3*time.Hour, func() bool { return s.unfinished(repo) == 0 }) {
					t.Fatalf("%d matrix jobs left after 3 hours", s.unfinished(repo))
				}
				t.Logf("made %d, removed idle %d", s.created[repo.Key()], s.idleReaped[repo.Key()])
				// 8 places: 3 run, 1 waits for the next job, 4 go once. At the end the waiting one may go too.
				// The waiting one is also replaced each time it was idle for 5 limits of 2 minutes.
				most := 5 + int(s.at.Sub(now)/(10*time.Minute))
				if got := s.idleReaped[repo.Key()]; got > most {
					t.Errorf("%d idle runners removed over the matrix, want at most %d", got, most)
				}
				if got := s.created[repo.Key()]; got > 12+most {
					t.Errorf("%d runners made for 12 jobs, want at most %d", got, 12+most)
				}
			})
		}
	}
}

func TestQueuedJobsThatCanStartGetRunnersUpToTheMaximum(t *testing.T) {
	s := newSim(t)
	s.queue(repo, "", 24, 10*time.Minute)
	c := s.controller()
	s.run(c, 5*time.Minute, never)
	if s.running(repo, "") != 8 {
		t.Errorf("%d jobs running, want 8", s.running(repo, ""))
	}
	if !s.run(c, time.Hour, func() bool { return s.unfinished(repo) == 0 }) {
		t.Fatalf("%d jobs left", s.unfinished(repo))
	}
	if s.created[repo.Key()] != 24 || s.idleReaped[repo.Key()] != 0 {
		t.Errorf("made %d and removed %d idle, want 24 and 0", s.created[repo.Key()], s.idleReaped[repo.Key()])
	}
}

// A push while the matrix runs is served at once: its jobs have not waited as long as the idle runner.
func TestNewJobsInAHeldBackScopeGetRunnersAtOnce(t *testing.T) {
	s := newSim(t)
	s.maxParallel["m"] = 3
	s.queue(repo, "m", 12, 30*time.Minute)
	c := s.controller()
	s.run(c, 6*time.Minute, never)
	if len(s.runners) != 4 {
		t.Fatalf("%d services, want 3 busy and 1 waiting", len(s.runners))
	}
	s.queue(repo, "", 4, 10*time.Minute)
	s.run(c, 90*time.Second, never)
	if s.running(repo, "") != 4 {
		t.Errorf("%d of the 4 new jobs running after 90 s", s.running(repo, ""))
	}
}

// A runner that stays online and gets no job looks like a hold. It is replaced after a few limits, so
// it costs the scope minutes: 34 minutes without the hold, and hours when it kept the spare's place.
func TestARunnerThatNeverGetsAJobDoesNotStarveItsScope(t *testing.T) {
	for _, tc := range []struct {
		duds  int
		limit time.Duration
	}{{1, 45 * time.Minute}, {2, 45 * time.Minute}, {8, time.Hour}} {
		for _, poll := range []time.Duration{30 * time.Second, 2 * time.Minute} {
			t.Run(fmt.Sprintf("%d duds poll %s", tc.duds, poll), func(t *testing.T) {
				s := newSim(t)
				s.poll, s.duds = poll, tc.duds
				s.queue(repo, "", 20, 10*time.Minute)
				done := s.run(s.controller(), 7*time.Hour, func() bool { return s.unfinished(repo) == 0 })
				if took := s.at.Sub(now); !done || took > tc.limit {
					t.Errorf("the queue took %s, want at most %s", took, tc.limit)
				}
			})
		}
	}
}

// A runner seen idle for a moment before GitHub hands it its job does not show a hold: the scope still
// gets its whole pool back.
func TestASpareSeenIdleJustBeforeItsJobDoesNotKeepTheHold(t *testing.T) {
	for _, poll := range []time.Duration{30 * time.Second, 2 * time.Minute} {
		t.Run("poll "+poll.String(), func(t *testing.T) {
			s := newSim(t)
			s.poll, s.startup, s.handout = poll, poll-time.Second, 5*time.Second
			s.maxParallel["m"] = 0
			s.queue(repo, "m", 24, 10*time.Minute)
			c := s.controller()
			s.run(c, 10*time.Minute, never)
			delete(s.maxParallel, "m")
			released, most := s.at, 0
			done := s.run(c, 3*time.Hour, func() bool {
				most = max(most, s.running(repo, "m"))
				return s.unfinished(repo) == 0
			})
			// a poll of 2 minutes makes a spare every other cycle, so the first jobs end while the pool fills
			if took := s.at.Sub(released); !done || took > 55*time.Minute || most < 7 {
				t.Errorf("24 jobs took %s with at most %d at once, want at most 55m and 7 or more", took, most)
			}
		})
	}
}

// refusedRemovals is a GitHub that removes only the first few runners: the others turn busy just before, or
// the call fails.
type refusedRemovals struct {
	*sim
	err     error
	allowed int
}

func (r *refusedRemovals) DeleteRunner(context.Context, reconcile.Scope, int64) error {
	if r.allowed--; r.allowed >= 0 {
		return nil
	}
	return r.err
}

func TestARemovalThatDoesNotHappenMakesNoRoomForANewRunner(t *testing.T) {
	for _, refusal := range []error{ghapp.ErrBusy, errTest} {
		t.Run(refusal.Error(), func(t *testing.T) {
			s := newSim(t)
			s.maxParallel["m"] = 3
			s.queue(repo, "m", 12, 30*time.Minute)
			c := s.controller()
			s.run(c, 2*time.Minute, never)
			s.queue(other, "", 4, time.Minute)
			s.at = s.at.Add(3 * time.Minute)
			c.gh = &refusedRemovals{s, refusal, 2} // of the 4 planned, next to 4 creates
			_ = c.Cycle(context.Background())      // fails when the call fails
			if len(s.runners) != 8 || c.Status().Services != 8 || s.created[other.Key()] != 2 {
				t.Errorf("%d services, %d in the status and %d new, want the pool full at 8 with 2 new", len(s.runners), c.Status().Services, s.created[other.Key()])
			}
			c.gh = s
			s.run(c, 30*time.Second, never)
			if s.created[other.Key()] != 4 || len(s.runners) != 8 {
				t.Errorf("%d runners for the other scope and %d services once removals work, want 4 and 8", s.created[other.Key()], len(s.runners))
			}
		})
	}
}

// Railway may keep a finished container it could not delete; that must not take a place for good.
func TestAFinishedContainerThatCannotBeDeletedTakesNoPlace(t *testing.T) {
	gh := &fakeGH{jobs: map[string][]ghapp.Job{repo.Key(): {job(1, "railway", now)}}}
	rw := &fakeRW{deleteErr: errTest, services: []reconcile.Service{{ID: "s", Name: "rr-" + repo.Hash() + "-a", ScopeHash: repo.Hash(), CreatedAt: now.Add(-time.Hour), Exited: true}}}
	c := newC(gh, rw)
	c.cfg.Pools[0].MaxRunners = 1
	_ = c.Cycle(context.Background())
	if len(rw.created) != 1 {
		t.Errorf("%d runners made, want 1", len(rw.created))
	}
}

func TestTheCycleLineNamesTheScopesHeldBack(t *testing.T) {
	s := newSim(t)
	s.maxParallel["m"] = 0
	s.queue(repo, "m", 3, time.Minute)
	c := s.controller()
	var buf bytes.Buffer
	c.cfg.Log = slog.New(slog.NewTextHandler(&buf, nil))
	s.run(c, 90*time.Second, never)
	if !strings.Contains(buf.String(), "held_back=[]") || strings.Contains(buf.String(), "held_back=\"[railway") {
		t.Errorf("a hold is named before the idle limit:\n%s", buf.String())
	}
	s.run(c, 3*time.Minute, never)
	buf.Reset()
	s.run(c, s.poll, never)
	if want := "held_back=\"[railway " + repo.Key() + "]\""; !strings.Contains(buf.String(), want) {
		t.Errorf("no %s in:\n%s", want, buf.String())
	}
}

// Jobs that were held back and can start all at once (their limit is gone) fill the pool again.
func TestAScopeWhoseHeldBackJobsCanStartAgainFillsThePool(t *testing.T) {
	s := newSim(t)
	s.maxParallel["m"] = 3
	s.queue(repo, "m", 20, 30*time.Minute)
	c := s.controller()
	s.run(c, 6*time.Minute, never)
	delete(s.maxParallel, "m")
	s.run(c, 4*time.Minute, never)
	if s.running(repo, "m") != 8 {
		t.Errorf("%d jobs running 4 minutes after the limit went, want 8", s.running(repo, "m"))
	}
}

func TestASlowStartIsNotReadAsIdle(t *testing.T) {
	s := newSim(t)
	s.startup = 4 * time.Minute // longer than the idle limit
	s.maxParallel["m"] = 3
	s.queue(repo, "m", 12, 30*time.Minute)
	c := s.controller()
	s.run(c, 330*time.Second, never) // online for at most 90 s
	if s.idleReaped[repo.Key()] != 0 {
		t.Errorf("%d runners removed before they had been online for the idle limit", s.idleReaped[repo.Key()])
	}
	s.run(c, 3*time.Minute, never)
	if s.idleReaped[repo.Key()] != 4 {
		t.Errorf("%d runners removed past the limit, want 4", s.idleReaped[repo.Key()])
	}
}

// Other jobs of the scope come and go while the matrix runs: they are served, and their end does not
// leave the scope asking for more runners than one spare.
func TestOtherJobsNextToAHeldBackMatrixDoNotSetOffABurst(t *testing.T) {
	s := newSim(t)
	s.maxParallel["m"] = 3
	s.queue(repo, "m", 12, 25*time.Minute)
	c := s.controller()
	s.run(c, 6*time.Minute, never)
	made := s.created[repo.Key()]
	for i := 0; i < 4; i++ {
		s.queue(repo, "", 2, 5*time.Minute)
		s.run(c, 10*time.Minute, never)
	}
	started := 0
	for _, j := range s.jobs {
		if j.runner != "" {
			started++
		}
	}
	if s.running(repo, "") != 0 || started < 8+3 {
		t.Fatalf("%d jobs started: want the 8 others done and the matrix going on", started)
	}
	// 8 others and 3 matrix jobs let through at 25 minutes; anything above is a runner made for nothing
	if extra := s.created[repo.Key()] - made - 8 - 3; extra > 2 {
		t.Errorf("%d runners made beyond the jobs that ran, want at most 2", extra)
	}
}

func shortJobs(t *testing.T) *sim {
	s := newSim(t)
	s.poll = 2 * time.Minute
	s.maxParallel["m"] = 0 // held whole, as by a concurrency group
	s.queue(repo, "m", 40, 20*time.Second)
	return s
}

// Jobs that end between two cycles never show a busy runner, and still count as taken.
func TestShortJobsLetGoAfterAHoldFillThePoolAgain(t *testing.T) {
	s := shortJobs(t)
	c := s.controller()
	s.run(c, 10*time.Minute, never)
	if len(s.runners) != 1 {
		t.Fatalf("%d services while everything is held back, want 1", len(s.runners))
	}
	delete(s.maxParallel, "m")
	if !s.run(c, 32*time.Minute, func() bool { return s.unfinished(repo) == 0 }) {
		t.Errorf("%d of 40 short jobs left after 32 minutes", s.unfinished(repo))
	}
}

// failingCreates is a Railway that refuses to make services.
type failingCreates struct{ *sim }

func (failingCreates) Create(context.Context, reconcile.Pool, string, map[string]string) (string, error) {
	return "", errTest
}

// A create that failed left no spare to take, so it does not show that the jobs can start.
func TestAFailedCreateDoesNotEndTheHold(t *testing.T) {
	s := newSim(t)
	s.maxParallel["m"] = 3
	s.queue(repo, "m", 12, time.Hour)
	c := s.controller()
	s.run(c, 6*time.Minute, never)
	s.runners = nil
	c.rw = failingCreates{s}
	for i := 0; i < 5; i++ {
		if err := c.Cycle(context.Background()); err == nil {
			t.Fatal("the create did not fail")
		}
		s.runners = nil
	}
	if h := c.held["rr-"][repo.Key()]; h.Taken > 1 {
		t.Errorf("hold %+v after creates that all failed, want at most the one spare taken", h)
	}
}

func TestAnUnreadableScopeKeepsItsIdleTimeAndItsHold(t *testing.T) {
	gh := &fakeGH{
		jobs:    map[string][]ghapp.Job{repo.Key(): {job(1, "railway", now.Add(-time.Hour)), job(2, "railway", now.Add(-time.Hour))}},
		runners: map[string][]reconcile.Runner{repo.Key(): {{ID: 1, Name: "rr-" + repo.Hash() + "-a"}}},
	}
	rw := &fakeRW{services: []reconcile.Service{{ID: "s", Name: "rr-" + repo.Hash() + "-a", ScopeHash: repo.Hash(), CreatedAt: now.Add(-time.Hour)}}}
	c := newC(gh, rw)
	c.held["rr-"] = map[string]reconcile.Hold{repo.Key(): {Spare: true}}
	cycleBefore(t, c, 5*time.Minute)
	gh.jobsErr = map[string]error{repo.Key(): errTest}
	_ = c.Cycle(context.Background())
	if since := c.idleSince[repo.Key()]["rr-"+repo.Hash()+"-a"]; !since.Equal(now.Add(-5 * time.Minute)) {
		t.Errorf("idle since %s, want the first sighting kept", since)
	}
	if _, held := c.held["rr-"][repo.Key()]; !held {
		t.Error("the hold is gone after a cycle that could not read the scope")
	}
	gh.jobsErr = nil
	if err := c.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rw.created) != 0 {
		t.Errorf("created %v for jobs held back", rw.created)
	}
}

func TestJobsQueuedExactlyTheLimitOrWithNoKnownTimeAreNotOld(t *testing.T) {
	got := queuedLongerThan(time.Minute, now, map[string][]ghapp.Job{repo.Key(): {
		job(1, "railway", now.Add(-time.Minute)), job(2, "railway", time.Time{}), job(3, "railway", now.Add(-61*time.Second)), job(4, "railway", now),
	}})
	if got[repo.Key()] != 1 {
		t.Errorf("%d old jobs, want 1", got[repo.Key()])
	}
}

// fifthScopeWait is how long a scope with one new job waits for its runner when it is listed at that
// place among n scopes, each with a matrix whose limit is maxParallel.
func fifthScopeWait(t *testing.T, n, maxParallel, at int, length time.Duration) time.Duration {
	s := newSim(t)
	var scopes []reconcile.Scope
	for i := range n {
		sc := reconcile.Scope{Kind: "repo", Owner: "acme", Repo: fmt.Sprintf("held-%d", i)}
		s.maxParallel[sc.Repo] = maxParallel
		s.queue(sc, sc.Repo, 12, length)
		scopes = append(scopes, sc)
	}
	c := s.controllerFor(slices.Insert(scopes, at, other)...)
	s.run(c, 5*time.Minute, never)
	if len(s.runners) != 8 {
		t.Fatalf("%d services, want the pool full", len(s.runners))
	}
	s.queue(other, "", 1, time.Minute)
	queued := s.at
	if !s.run(c, 30*time.Minute, func() bool { return s.created[other.Key()] == 1 }) {
		t.Fatalf("listed at %d, no runner within 30 minutes", at)
	}
	return s.at.Sub(queued)
}

// Issue #71: the spares of four scopes at max-parallel 1 are replaced after five idle limits, and the
// places went back to them, so a fifth scope waited for hours when it was listed last.
func TestAScopeGetsItsRunnerAsSoonWhereverItIsListed(t *testing.T) {
	for _, tc := range []struct {
		name           string
		n, maxParallel int
		length         time.Duration
	}{
		{"four at max-parallel 1", 4, 1, 30 * time.Minute},
		{"four at max-parallel 1 with short jobs", 4, 1, 5 * time.Minute},
		{"eight held back whole", 8, 0, 30 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := fifthScopeWait(t, tc.n, tc.maxParallel, 0, tc.length)
			if first > 10*time.Minute {
				t.Errorf("listed first it waited %s, want at most the five idle limits", first)
			}
			for at := 1; at <= tc.n; at++ {
				if got := fifthScopeWait(t, tc.n, tc.maxParallel, at, tc.length); got != first {
					t.Errorf("listed at %d it waited %s, want %s as when it is first", at, got, first)
				}
			}
		})
	}
}

// A matrix that goes on still counts as held back. It must not lose its places one by one to a scope
// with a long queue: it takes 4 hours when held-back scopes only get what the others leave.
func TestAMatrixKeepsItsPaceNextToALongQueue(t *testing.T) {
	for _, scopes := range [][]reconcile.Scope{{repo, other}, {other, repo}} {
		t.Run(scopes[0].Key()+" first", func(t *testing.T) {
			s := newSim(t)
			s.maxParallel["m"] = 3
			s.queue(repo, "m", 12, 10*time.Minute)
			c := s.controllerFor(scopes...)
			s.run(c, 6*time.Minute, never)
			s.queue(other, "", 120, 13*time.Minute)
			if !s.run(c, time.Hour, func() bool { return s.unfinished(repo) == 0 }) {
				t.Errorf("%d of 12 matrix jobs left after an hour next to the queue", s.unfinished(repo))
			}
		})
	}
}

// A scope left without a runner cannot show that its jobs were let go. Next to scopes with long queues,
// which are without one too each time a job ends, it still gets its turn.
func TestAReleasedScopeWithNoRunnerGetsItsTurnNextToLongQueues(t *testing.T) {
	for _, places := range []int{1, 2, 8} {
		t.Run(fmt.Sprintf("%d places", places), func(t *testing.T) {
			s := newSim(t)
			s.maxParallel["m"] = 0
			s.queue(repo, "m", 6, 10*time.Minute)
			scopes := []reconcile.Scope{repo}
			for i := range places {
				scopes = append(scopes, reconcile.Scope{Kind: "repo", Owner: "acme", Repo: fmt.Sprintf("long-%d", i)})
			}
			c := s.controllerFor(scopes...)
			c.cfg.Pools[0].MaxRunners = places
			s.run(c, 6*time.Minute, never)
			for i, sc := range scopes[1:] {
				s.queue(sc, "", 40, 10*time.Minute+time.Duration(i)*17*time.Second)
			}
			s.run(c, 20*time.Minute, never)
			delete(s.maxParallel, "m")
			if !s.run(c, 15*time.Minute, func() bool { return s.running(repo, "m") > 0 }) {
				t.Error("no job of the released scope started within 15 minutes, though a job ends every 10")
			}
		})
	}
}

// refusedScope is a GitHub that makes no runner for one scope, as when a permission is missing.
type refusedScope struct {
	*sim
	key string
}

func (r *refusedScope) JITConfig(ctx context.Context, sc reconcile.Scope, name, label string) (string, int64, error) {
	if sc.Key() == r.key {
		return "", 0, errTest
	}
	return r.sim.JITConfig(ctx, sc, name, label)
}

// A scope whose creates all fail never has a runner. It must not win every turn from a held-back one.
func TestAScopeThatGetsNoRunnerDoesNotStopAHeldBackMatrix(t *testing.T) {
	s := newSim(t)
	s.maxParallel["m"] = 3
	s.queue(repo, "m", 12, 10*time.Minute)
	c := s.controller()
	c.gh, c.cfg.MaxCreatePerCycle = &refusedScope{s, other.Key()}, 1
	s.run(c, 6*time.Minute, never)
	s.queue(other, "", 20, time.Minute)
	for end := s.at.Add(3 * time.Hour); s.at.Before(end) && s.unfinished(repo) > 0; {
		_ = c.Cycle(context.Background()) // fails with the other scope's create
		for range s.poll / time.Second {
			s.tick()
		}
	}
	if left := s.unfinished(repo); left > 0 {
		t.Errorf("%d of 12 matrix jobs left after 3 hours", left)
	}
}
