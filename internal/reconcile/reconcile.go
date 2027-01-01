// Package reconcile decides what to create and what to remove. It is pure: the controller
// loads the facts (queued jobs, Railway services, GitHub runners) and applies the plan.
package reconcile

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"
	"sort"
	"time"
)

// Scope is where a runner registers: a whole org, or one repository (a personal account has
// no org runners, so its repositories each get their own).
type Scope struct {
	Kind  string // "org" or "repo"
	Owner string
	Repo  string
}

// Key is the scope as written in configuration: org:acme or repo:acme/app.
func (s Scope) Key() string {
	if s.Kind == "org" {
		return "org:" + s.Owner
	}
	return "repo:" + s.Owner + "/" + s.Repo
}

// Hash is six hex characters of the key, carried in a service's name so a service can be
// matched to its scope without reading its variables.
func (s Scope) Hash() string {
	h := sha256.Sum256([]byte(s.Key()))
	return hex.EncodeToString(h[:])[:6]
}

// Pool is one kind of runner the controller keeps: the jobs that ask for Label run on services
// made from Image, named with Prefix, at most MaxRunners at a time, registered in Scopes. Make plans
// one pool at a time.
type Pool struct {
	Label      string
	Image      string
	Prefix     string // e.g. "rr-"; no two pools share one, and none starts another
	Region     string // Railway region of its runners; empty leaves it to Railway
	MaxRunners int
	Scopes     []Scope
}

// Service is one runner service on Railway.
type Service struct {
	ID        string
	Name      string
	ScopeHash string
	CreatedAt time.Time
	Exited    bool // the container ended (completed, failed, crashed or removed)
}

// Runner is one runner GitHub knows of in a scope.
type Runner struct {
	ID      int64
	Name    string
	Busy    bool
	Offline bool // registered but not connected: a JIT runner is offline until its container starts

	IdleSince time.Time // when an idle runner (online, not busy) was first seen so
}

// RegisterLag is how long a new runner may take to show in GitHub's list after its JIT config was
// made. A service older than this whose runner is not listed is finished.
const RegisterLag = time.Minute

// maxIdleTTLs is how many IdleTTLs a runner may stay idle at all, whatever is queued. One that never gets
// a job, though jobs could start, looks like the spare of a held scope and would keep its place.
const maxIdleTTLs = 5

// Params are the knobs.
type Params struct {
	MaxRunners        int
	MaxCreatePerCycle int
	StartupGrace      time.Duration // how long a service may take to register
	IdleTTL           time.Duration // how long a surplus idle runner is kept, and how long one waits before it shows jobs are held back
	MaxAge            time.Duration // the job timeout plus a margin
	Scopes            []Scope
}

// Input is what Make decides from.
type Input struct {
	Now      time.Time
	Params   Params
	Queued   map[string]int // scope key -> queued jobs wanting a runner
	Old      map[string]int // scope key -> how many of Queued have been queued for longer than IdleTTL
	Services []Service
	Runners  map[string][]Runner // scope key -> registered runners
	Held     map[string]Hold     // the Held of the last plan
}

// Hold is what is remembered of a scope whose queued jobs GitHub is holding back (max-parallel, a
// concurrency group). GitHub lists those jobs as queued, but a runner that stayed idle for IdleTTL
// next to jobs queued as long shows it has none to hand out. Such a scope keeps one spare runner for
// the next job let through. When spares are taken one after another and none stays idle for IdleTTL,
// the jobs can start again, and the allowance doubles until it covers the queue.
type Hold struct {
	Taken int  // times in a row every spare was taken, none of them idle past IdleTTL
	Spare bool // the scope had a spare, idle or starting, when the last cycle ended
}

// allowance is how many idle or starting runners the held-back jobs may have.
func (h Hold) allowance() int {
	if h.Taken < 2 {
		return 1
	}
	return 1 << (h.Taken - 1)
}

// next is the hold after a cycle that found old jobs queued past IdleTTL, stale runners idle past it,
// and supply runners idle or starting. ok is false when nothing is held back.
func (h Hold) next(held bool, old, stale, supply int) (_ Hold, ok bool) {
	switch {
	case old == 0 || !held && stale == 0:
		return Hold{}, false
	case stale > 0:
		return Hold{}, true
	case supply == 0 && h.Spare && h.allowance() < old:
		h.Taken++
	}
	return h, true
}

// Create asks for one more runner service in a scope.
type Create struct{ Scope string }

// Reap asks to remove a service, first its runner when RunnerID is set.
type Reap struct {
	Service  Service
	Scope    string
	RunnerID int64
	Force    bool // remove even if the runner is busy
	Reason   string
}

// Plan is the answer.
type Plan struct {
	Create []Create
	Reap   []Reap
	Held   map[string]Hold // scope key -> its hold, for the next cycle's Input; a scope not in Params keeps its own

	Online     []Service // services whose runner has come online, one that has run its job and is gone included
	EndedFirst []Service // services that ended, or used up the startup grace, before their runner came online
}

// Made notes that a planned create went through, so a held scope has a spare to be taken; one that
// failed must not count as taken in the next cycle.
func (p Plan) Made(scope string) { p.spare(scope, true) }

// spare notes whether a held scope has a spare that can be taken by the next cycle.
func (p Plan) spare(scope string, has bool) {
	if h, ok := p.Held[scope]; ok {
		h.Spare = has
		p.Held[scope] = h
	}
}

// Make is the plan for one cycle.
//
// A service is supply for its scope while it is starting (not listed yet, inside RegisterLag, or one that is still
// offline, inside the startup grace) or idle (registered, online, not busy). A busy runner is never touched, except past MaxAge,
// and a service whose container ended or whose runner GitHub no longer lists is dead and goes. The demand
// is the queued jobs, but for those held back (see Hold). An idle runner beyond the demand goes once it has
// been idle for longer than IdleTTL, oldest first, and one idle for maxIdleTTLs times that is replaced. New services are created for the demand supply does not
// cover, up to MaxRunners in all and MaxCreatePerCycle in a cycle, one scope at a time in turn (see offer).
func Make(in Input) Plan {
	p := Plan{Held: map[string]Hold{}}
	maps.Copy(p.Held, in.Held)
	known := map[string]Scope{}
	for _, s := range in.Params.Scopes {
		known[s.Hash()] = s
	}
	alive := 0
	supply := map[string]int{}
	runners := map[string]int{} // scope key -> its services that count in alive
	idles := map[string][]idleService{}
	for _, sv := range in.Services {
		age := in.Now.Sub(sv.CreatedAt)
		sc, ok := known[sv.ScopeHash]
		if !ok {
			// a scope taken out of the configuration may still have a job running: its services
			// go when their container ended or when the job timeout has passed
			if sv.Exited || age > in.Params.MaxAge {
				p.Reap = append(p.Reap, Reap{Service: sv, Reason: "scope no longer configured"})
			} else {
				alive++
			}
			continue
		}
		key := sc.Key()
		var runner *Runner
		for i, r := range in.Runners[key] {
			if r.Name == sv.Name {
				runner = &in.Runners[key][i]
			}
		}
		p.noteStart(sv, runner, age, in.Params.StartupGrace)
		switch {
		case sv.Exited:
			p.Reap = append(p.Reap, Reap{Service: sv, Scope: key, RunnerID: neverConnected(runner), Reason: "container ended"})
		case age > in.Params.MaxAge:
			rid := int64(0)
			if runner != nil {
				rid = runner.ID
			}
			p.Reap = append(p.Reap, Reap{Service: sv, Scope: key, RunnerID: rid, Force: true, Reason: "past the job timeout"})
		case runner == nil && age > RegisterLag:
			// the JIT runner was registered before the service was made, so one that GitHub no
			// longer lists has run its job (or never connected); Railway keeps an exited container
			// as SUCCESS, so this, not Exited, is how a finished service is seen
			p.Reap = append(p.Reap, Reap{Service: sv, Scope: key, Reason: "runner gone"})
		case runner != nil && runner.Busy:
			alive++
			runners[key]++
		case runner != nil && runner.Offline && age > in.Params.StartupGrace:
			// a JIT runner is registered the moment it is made and stays offline until its
			// container connects: offline past the grace means the container is hung or gone
			p.Reap = append(p.Reap, Reap{Service: sv, Scope: key, RunnerID: runner.ID, Reason: "never came online"})
		case runner == nil || runner.Offline:
			alive++
			runners[key]++
			supply[key]++
		default:
			alive++
			runners[key]++
			supply[key]++
			idles[key] = append(idles[key], idleService{sv, *runner})
		}
	}
	claims := make([]*claim, 0, len(in.Params.Scopes))
	for _, sc := range in.Params.Scopes {
		key := sc.Key()
		list := idles[key]
		surplus := supply[key] - p.demand(in, key, list, supply[key])
		_, held := p.Held[key]
		cl := &claim{scope: key, held: held}
		sort.Slice(list, func(i, j int) bool { return list[i].svc.CreatedAt.Before(list[j].svc.CreatedAt) })
		for _, c := range list {
			reason := in.idleReap(c.runner, surplus)
			if reason == "" {
				continue
			}
			p.Reap = append(p.Reap, Reap{Service: c.svc, Scope: key, RunnerID: c.runner.ID, Reason: reason})
			surplus--
			supply[key]--
			runners[key]--
			alive--
			cl.replaced = true
		}
		cl.need, cl.runners = -surplus, runners[key]
		claims = append(claims, cl)
		p.spare(key, supply[key] > 0)
	}
	p.offer(claims, min(in.Params.MaxRunners-alive, in.Params.MaxCreatePerCycle))
	return p
}

// neverConnected is the ID of a runner listed offline and not busy, which GitHub keeps after its container
// ended; 0 for any other and for one that is not listed.
func neverConnected(r *Runner) int64 {
	if r == nil || r.Busy || !r.Offline {
		return 0
	}
	return r.ID
}

// noteStart sorts the service into Online or EndedFirst, or neither while its start is still open. A
// runner GitHub no longer lists has run its job, as in Make. One listed offline never connected, unless
// it is busy: its container was killed during a job.
func (p *Plan) noteStart(sv Service, runner *Runner, age, grace time.Duration) {
	switch {
	case runner == nil:
		if age > RegisterLag {
			p.Online = append(p.Online, sv)
		}
	case runner.Busy || !runner.Offline:
		p.Online = append(p.Online, sv)
	case sv.Exited || age > grace:
		p.EndedFirst = append(p.EndedFirst, sv)
	}
}

// claim is what one scope asks for when free places are handed out.
type claim struct {
	scope    string
	need     int  // runners it wants beyond those it has
	runners  int  // runners it has: busy, idle, starting or planned in this cycle
	held     bool // its old queued jobs count as held back
	replaced bool // this plan removes an idle runner of it
}

// offer hands out room places, one scope at a time in turn.
func (p *Plan) offer(claims []*claim, room int) {
	for made := true; made; {
		made = false
		for _, c := range claims {
			if room <= 0 || c.need <= 0 || c.yields(claims) {
				continue
			}
			p.Create = append(p.Create, Create{Scope: c.scope})
			c.need--
			c.runners++
			room--
			made = true
		}
	}
}

// yields says whether a held-back scope gives up its turn: another that is not held back needs a runner
// and has no more of them. It is not simply served last: a matrix that goes on counts as held back too,
// and would lose its places one by one to a scope with a long queue. Nor does a scope with no runner at
// all yield, but for the cycle that removes its idle one: only a runner can show that its jobs may start.
func (c *claim) yields(claims []*claim) bool {
	if !c.held || c.runners == 0 && !c.replaced {
		return false
	}
	return slices.ContainsFunc(claims, func(o *claim) bool {
		return !o.held && o.need > 0 && o.runners <= c.runners
	})
}

// idleService is a service whose runner is online and has no job.
type idleService struct {
	svc    Service
	runner Runner
}

func (in Input) idleFor(r Runner) time.Duration { return in.Now.Sub(r.IdleSince) }

// idleReap is why an idle runner of a scope with that surplus should go; empty when it stays.
func (in Input) idleReap(r Runner, surplus int) string {
	idle := in.idleFor(r)
	switch {
	case surplus > 0 && idle > in.Params.IdleTTL:
		return "idle beyond demand"
	case idle > maxIdleTTLs*in.Params.IdleTTL:
		return "never got a job"
	}
	return ""
}

// demand is how many idle or starting runners the scope should have, and moves its hold on: one per
// queued job, but only the hold's allowance for the jobs that have waited long enough to count as held back.
func (p *Plan) demand(in Input, key string, idles []idleService, supply int) int {
	stale := 0
	for _, c := range idles {
		if in.idleFor(c.runner) > in.Params.IdleTTL {
			stale++
		}
	}
	old := in.Old[key]
	last, held := in.Held[key]
	h, held := last.next(held, old, stale, supply)
	if !held {
		delete(p.Held, key)
		return in.Queued[key]
	}
	p.Held[key] = h
	return in.Queued[key] - old + min(old, h.allowance())
}
