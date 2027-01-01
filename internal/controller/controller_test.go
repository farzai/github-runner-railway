package controller

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/farzai/github-runner-railway/internal/ghapp"
	"github.com/farzai/github-runner-railway/internal/reconcile"
	"github.com/farzai/github-runner-railway/internal/webhook"
)

var (
	org  = reconcile.Scope{Kind: "org", Owner: "acme"}
	repo = reconcile.Scope{Kind: "repo", Owner: "acme", Repo: "app"}
	now  = time.Date(2026, 10, 17, 12, 0, 0, 0, time.UTC)

	errTest = errors.New("github 502")
)

func webhookSig(secret, body string) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

type fakeGH struct {
	mu      sync.Mutex
	jobs    map[string][]ghapp.Job
	runners map[string][]reconcile.Runner
	jobsErr map[string]error
	runsErr map[string]error // Runners fails with it for the scope
	busy    map[int64]bool
	deleted []int64
	jit     []string
	labels  map[string]string // runner name -> the label its JIT config registered
	nextID  int64
	delErr  error  // DeleteRunner fails with it
	hold    func() // when set, QueuedJobs calls it first: a test holds a cycle open with it

	reads, runnerReads map[string]int // scope key -> QueuedJobs / Runners calls
}

// QueuedJobs answers the scope's jobs; a job a test wrote with no label is the default pool's
// (railway), the label every single-pool test serves.
func (f *fakeGH) QueuedJobs(_ context.Context, s reconcile.Scope) ([]ghapp.Job, error) {
	if f.hold != nil {
		f.hold()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[s.Key()]++
	jobs := append([]ghapp.Job(nil), f.jobs[s.Key()]...)
	for i := range jobs {
		if jobs[i].Label == "" {
			jobs[i].Label = "railway"
		}
	}
	return jobs, f.jobsErr[s.Key()]
}
func (f *fakeGH) Runners(_ context.Context, s reconcile.Scope) ([]reconcile.Runner, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runnerReads == nil {
		f.runnerReads = map[string]int{}
	}
	f.runnerReads[s.Key()]++
	return f.runners[s.Key()], f.runsErr[s.Key()]
}
func (f *fakeGH) JITConfig(_ context.Context, s reconcile.Scope, name, label string) (string, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	f.jit = append(f.jit, s.Key()+" "+name)
	if f.labels == nil {
		f.labels = map[string]string{}
	}
	f.labels[name] = label
	return "JIT-" + name, 1000 + f.nextID, nil
}
func (f *fakeGH) DeleteRunner(_ context.Context, _ reconcile.Scope, id int64) error {
	if f.busy[id] {
		return ghapp.ErrBusy
	}
	if f.delErr != nil {
		return f.delErr
	}
	f.deleted = append(f.deleted, id)
	return nil
}

type fakeRW struct {
	services  []reconcile.Service
	created   []string
	vars      map[string]map[string]string
	images    map[string]string // service name -> image
	regions   map[string]string // service name -> region
	deleted   []string
	createErr error
	deleteErr error
}

func (f *fakeRW) List(context.Context) ([]reconcile.Service, error) { return f.services, nil }
func (f *fakeRW) Create(_ context.Context, p reconcile.Pool, name string, vars map[string]string) (string, error) {
	if f.createErr != nil {
		return "", f.createErr
	}
	f.created = append(f.created, name)
	if f.vars == nil {
		f.vars, f.images, f.regions = map[string]map[string]string{}, map[string]string{}, map[string]string{}
	}
	f.vars[name], f.images[name], f.regions[name] = vars, p.Image, p.Region
	return "id-" + name, nil
}
func (f *fakeRW) Delete(_ context.Context, id string) error {
	if f.deleteErr != nil {
		return f.deleteErr
	}
	f.deleted = append(f.deleted, id)
	return nil
}

func newC(gh *fakeGH, rw *fakeRW) *Controller {
	c := New(Config{
		Pools:             []reconcile.Pool{{Label: "railway", Image: "img", Prefix: "rr-", MaxRunners: 10, Scopes: []reconcile.Scope{org, repo}}},
		MaxCreatePerCycle: 5,
		StartupGrace:      3 * time.Minute, IdleTTL: 2 * time.Minute, MaxAge: 6 * time.Hour, AlertAfter: 5 * time.Minute,
	}, gh, rw)
	c.now = func() time.Time { return now }
	return c
}

// cycleBefore runs a cycle d ago, so the runners idle in it have been idle for d at now.
func cycleBefore(t *testing.T, c *Controller, d time.Duration) {
	t.Helper()
	c.now = func() time.Time { return now.Add(-d) }
	if err := c.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.now = func() time.Time { return now }
}

func TestACycleCreatesARunnerServiceWithItsJITConfigForEachQueuedJob(t *testing.T) {
	gh := &fakeGH{jobs: map[string][]ghapp.Job{repo.Key(): {{ID: 1, Repo: "acme/app", CreatedAt: now}, {ID: 2, Repo: "acme/app", CreatedAt: now}}}}
	rw := &fakeRW{}
	if err := newC(gh, rw).Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rw.created) != 2 {
		t.Fatalf("created %v", rw.created)
	}
	for _, name := range rw.created {
		if !strings.HasPrefix(name, "rr-"+repo.Hash()+"-") {
			t.Errorf("name %q does not carry the scope hash", name)
		}
		v := rw.vars[name]
		if v["ACTIONS_RUNNER_INPUT_JITCONFIG"] != "JIT-"+name {
			t.Errorf("vars %v: the runner needs its own JIT config", v)
		}
	}
	if rw.created[0] == rw.created[1] {
		t.Error("two services got the same name")
	}
}

func TestNothingQueuedCreatesNothing(t *testing.T) {
	gh, rw := &fakeGH{}, &fakeRW{}
	if err := newC(gh, rw).Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rw.created)+len(rw.deleted)+len(gh.jit) != 0 {
		t.Errorf("acted: %v %v %v", rw.created, rw.deleted, gh.jit)
	}
}

func TestAServiceThatCannotBeCreatedHasItsRunnerRemoved(t *testing.T) {
	gh := &fakeGH{jobs: map[string][]ghapp.Job{org.Key(): {{ID: 1, CreatedAt: now}}}}
	rw := &fakeRW{createErr: errors.New("railway down")}
	c := newC(gh, rw)
	if err := c.Cycle(context.Background()); err == nil {
		t.Error("want the failure reported")
	}
	if len(gh.deleted) != 1 || gh.deleted[0] != 1001 {
		t.Errorf("deleted runners %v: a registered runner with no service must not be left", gh.deleted)
	}
}

func TestIfGitHubCannotBeReadForAScopeItsServicesAreLeftAlone(t *testing.T) {
	old := reconcile.Service{ID: "s1", Name: "rr-" + org.Hash() + "-a", ScopeHash: org.Hash(), CreatedAt: now.Add(-time.Hour)}
	gh := &fakeGH{jobsErr: map[string]error{org.Key(): errors.New("github 502")}}
	rw := &fakeRW{services: []reconcile.Service{old}}
	c := newC(gh, rw)
	_ = c.Cycle(context.Background())
	if len(rw.deleted) != 0 {
		t.Errorf("deleted %v: with no view of GitHub nothing may be reaped", rw.deleted)
	}
}

func TestAReapDeletesTheRunnerFirstAndSkipsTheServiceWhenTheRunnerIsBusy(t *testing.T) {
	idle := reconcile.Service{ID: "s-idle", Name: "rr-" + org.Hash() + "-i", ScopeHash: org.Hash(), CreatedAt: now.Add(-10 * time.Minute)}
	race := reconcile.Service{ID: "s-race", Name: "rr-" + org.Hash() + "-r", ScopeHash: org.Hash(), CreatedAt: now.Add(-11 * time.Minute)}
	gh := &fakeGH{
		runners: map[string][]reconcile.Runner{org.Key(): {{ID: 5, Name: idle.Name}, {ID: 6, Name: race.Name}}},
		busy:    map[int64]bool{6: true}, // picked up a job between the listing and the delete
	}
	rw := &fakeRW{services: []reconcile.Service{idle, race}}
	c := newC(gh, rw)
	cycleBefore(t, c, 5*time.Minute)
	if err := c.Cycle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(rw.deleted) != 1 || rw.deleted[0] != "s-idle" {
		t.Errorf("deleted %v, want only s-idle: the runner that turned busy is kept because GitHub refuses to delete it", rw.deleted)
	}
}

func TestAJobQueuedTooLongWithoutARunnerRaisesOneAlert(t *testing.T) {
	gh := &fakeGH{jobs: map[string][]ghapp.Job{org.Key(): {{ID: 9, Repo: "acme/a", CreatedAt: now.Add(-10 * time.Minute)}}}}
	rw := &fakeRW{createErr: errors.New("railway down")}
	var alerts []string
	c := newC(gh, rw)
	c.cfg.Alert = func(msg string) { alerts = append(alerts, msg) }
	_ = c.Cycle(context.Background())
	_ = c.Cycle(context.Background())
	if len(alerts) != 1 || !strings.Contains(alerts[0], "acme/a") {
		t.Errorf("alerts %v, want exactly one naming the repository", alerts)
	}
}

func TestNoAlertWhileARunnerIsComing(t *testing.T) {
	gh := &fakeGH{jobs: map[string][]ghapp.Job{org.Key(): {{ID: 9, Repo: "acme/a", CreatedAt: now.Add(-10 * time.Minute)}}}}
	rw := &fakeRW{services: []reconcile.Service{{ID: "s", Name: "rr-" + org.Hash() + "-a", ScopeHash: org.Hash(), CreatedAt: now.Add(-30 * time.Second)}}}
	var alerts []string
	c := newC(gh, rw)
	c.cfg.Alert = func(msg string) { alerts = append(alerts, msg) }
	_ = c.Cycle(context.Background())
	if len(alerts) != 0 {
		t.Errorf("alerts %v", alerts)
	}
}

func TestNudgeWakesTheLoopAndManyNudgesCollapse(t *testing.T) {
	c := newC(&fakeGH{}, &fakeRW{})
	for i := 0; i < 100; i++ {
		c.Nudge()
	}
	select {
	case <-c.wake:
	default:
		t.Fatal("no wake-up")
	}
	select {
	case <-c.wake:
		t.Error("nudges must collapse into one wake-up")
	default:
	}
}

func TestOnlyAQueuedEventWakesTheLoop(t *testing.T) {
	c := newC(&fakeGH{}, &fakeRW{})
	for _, action := range []string{"in_progress", "completed", "waiting"} {
		c.OnEvent(webhook.Event{Action: action})
	}
	select {
	case <-c.wake:
		t.Error("a non-queued event woke a full scan: with many repositories each scan costs dozens of API calls")
	default:
	}
	c.OnEvent(webhook.Event{Action: "queued"})
	select {
	case <-c.wake:
	default:
		t.Error("a queued event must wake the loop")
	}
}

func TestAnUnreadableScopeKeepsItsAlertMarksSoAlertsDoNotRepeat(t *testing.T) {
	gh := &fakeGH{jobs: map[string][]ghapp.Job{org.Key(): {{ID: 9, Repo: "acme/a", CreatedAt: now.Add(-10 * time.Minute)}}}}
	rw := &fakeRW{createErr: errors.New("railway down")}
	var alerts []string
	c := newC(gh, rw)
	c.cfg.Alert = func(msg string) { alerts = append(alerts, msg) }
	_ = c.Cycle(context.Background())
	gh.jobsErr = map[string]error{org.Key(): errors.New("github 502")}
	_ = c.Cycle(context.Background())
	gh.jobsErr = nil
	_ = c.Cycle(context.Background())
	jobAlerts := 0
	for _, a := range alerts {
		if strings.HasPrefix(a, "job ") {
			jobAlerts++
		}
	}
	if jobAlerts != 1 {
		t.Errorf("alerts %v, want one late-job alert: a cycle that could not read GitHub must not forget what it already alerted", alerts)
	}
}

func TestRunStopsWhileWaitingOutTheGapWhenTheContextEnds(t *testing.T) {
	c := newC(&fakeGH{}, &fakeRW{})
	c.cfg.MinGap = time.Hour
	c.cfg.Interval = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	time.Sleep(50 * time.Millisecond)
	c.Nudge()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not stop on cancel while sleeping the gap")
	}
}
