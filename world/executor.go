// Package world executes the core's effects: it journals each record before
// the effects that follow it, fsyncs before a destructive effect or a new
// driver object (I1), runs each lease's queues in order, and rebuilds the
// state at start from the journal and the machine (docs/design.md §3, L2).
package world

import (
	"errors"
	"fmt"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

// Job is one effect handed to the machine; Seq numbers effects in the order
// the core issued them.
type Job struct {
	Seq    uint64
	Effect core.Effect
}

// Machine runs effects against the platform, the drivers and the clients.
type Machine interface {
	// Run starts one effect that is not a record, a reply or an owner batch.
	// It answers with exactly one completion input through done, called on
	// the executor's goroutine, now or later.
	Run(j Job, done func(core.Input))
	Reply(r core.Reply)
	Ask(a core.AskOwners)
}

// Journal is the redo log: one append per reduction, fsynced when asked,
// and a compaction weighed once the reduction's effects are handed on.
type Journal interface {
	Append(recs []core.Effect, sync bool) error
	CompactIfDue() error
}

// Plans writes a lease's plan.json, its record at create and at shed, which
// a lease whose journal records are lost is rebuilt from (L2).
type Plans interface {
	WritePlan(l *core.Lease) error
}

// Observer sees each step of the executor; the daemon logs, the simulation
// checks. A nil func is a step nobody watches.
type Observer struct {
	Reduced   func(in core.Input, effs []core.Effect) // after the reducer, before the journal
	Executed  func(in core.Input, effs []core.Effect) // once its records are written and its effects handed on
	Queued    func(j Job)                             // its record is written, and synced if asked
	Recovered func(r Recovery, effs []core.Effect)    // the state is rebuilt, before its effects run
}

// Executor owns the state. It is not safe for concurrent use: the daemon
// calls it from one goroutine, and done callbacks must run there too.
type Executor struct {
	st     *core.State
	log    Journal
	plans  Plans
	m      Machine
	obs    Observer
	queues map[core.Queue]*queue
	inbox  []pending
	busy   bool
	seq    uint64
	shed   map[core.LeaseID]bool // the lease's plan.json holds its shed record
	err    error
}

type queue struct {
	jobs []Job
	run  bool // its head is running
}

// pending is an input to reduce; free names the queue whose running effect
// it completes, which may start its next effect once it is reduced.
type pending struct {
	in   core.Input
	free *core.Queue
}

// New makes an executor with no state; Recover gives it one.
func New(log Journal, plans Plans, m Machine, obs Observer) *Executor {
	return &Executor{log: log, plans: plans, m: m, obs: obs, queues: map[core.Queue]*queue{}, shed: map[core.LeaseID]bool{}}
}

// Err is the error that stopped the executor, if any.
func (x *Executor) Err() error { return x.err }

// State is the core's state, for reads.
func (x *Executor) State() *core.State { return x.st }

// Idle reports whether nothing of the lease is queued or running.
func (x *Executor) Idle(id core.LeaseID) bool {
	for _, client := range []bool{false, true} {
		if q := x.queues[core.Queue{Lease: id, Client: client}]; q != nil && (q.run || len(q.jobs) > 0) {
			return false
		}
	}
	return true
}

// Recover rebuilds the state from the journal's live records and the
// machine (L2), then runs what the rebuilt state implies was in flight.
func (x *Executor) Recover(leases []core.Lease, calls []core.Call, scan Scan) error {
	r, err := Reconcile(leases, calls, scan)
	if err != nil {
		return err
	}
	for _, l := range r.Leases {
		if err := x.upgradePlan(l.Key, scan); err != nil {
			return err
		}
	}
	st, effs := core.Recover(r.Leases, r.Calls, r.Observed)
	x.st = st
	for _, l := range r.Leases {
		_, shed := l.State.(core.Shed)
		x.shed[l.ID] = shed
	}
	if x.obs.Recovered != nil {
		x.obs.Recovered(r, effs)
	}
	x.busy = true
	x.execute(effs)
	x.drain()
	return x.err
}

// upgradePlan rewrites a lease's plan.json of an older major in this one,
// as it reads, so the release that drops the older major's converter reads
// it (docs/design.md §3, Storage). One that cannot be read or decoded is
// left as it is: the start goes on, as it did before.
func (x *Executor) upgradePlan(k core.Key, scan Scan) error {
	b, ok, err := scan.ReadPlan(k)
	if err != nil || !ok || journal.Current(b) {
		return nil
	}
	l, err := journal.DecodeLease(b)
	if err != nil {
		return nil
	}
	return x.plans.WritePlan(&l)
}

// Deliver reduces one input and executes what it returns. An error means a
// record could not be written: the executor stops, and the daemon must exit
// so that the next start replays what reached the disk.
func (x *Executor) Deliver(in core.Input) error {
	x.inbox = append(x.inbox, pending{in: in})
	if !x.busy {
		x.busy = true
		x.drain()
	}
	return x.err
}

func (x *Executor) drain() {
	for len(x.inbox) > 0 && x.err == nil {
		p := x.inbox[0]
		x.inbox = x.inbox[1:]
		if p.free != nil {
			if qu := x.queues[*p.free]; qu != nil {
				qu.run = false
			}
		}
		effs := core.Reduce(x.st, p.in)
		if x.obs.Reduced != nil {
			x.obs.Reduced(p.in, effs)
		}
		x.execute(effs)
		if p.free != nil && x.err == nil {
			x.pump(*p.free)
		}
		if x.obs.Executed != nil && x.err == nil {
			x.obs.Executed(p.in, effs)
		}
	}
	x.busy = false
}

// execute writes the records of one reduction in one append, fsynced if any
// asks for it, writes plan.json for a lease made or shed, then hands on the
// effects in order. Every record precedes every effect (I1).
func (x *Executor) execute(effs []core.Effect) {
	var recs []core.Effect
	sync := false
	for _, e := range effs {
		switch e := e.(type) {
		case core.JournalLease:
			recs = append(recs, e)
			sync = sync || e.Sync
		case core.JournalCall, core.Tombstone:
			recs = append(recs, e)
		default:
		}
	}
	if len(recs) > 0 { // guard:I1
		if err := x.log.Append(recs, sync); err != nil {
			x.err = err
			return
		}
	}
	for _, e := range recs {
		if err := x.plan(e); err != nil {
			x.err = err
			return
		}
	}
	var pumps []core.Queue
	for _, e := range effs {
		switch e := e.(type) {
		case core.JournalLease, core.JournalCall, core.Tombstone:
		case core.Reply:
			x.m.Reply(e)
		case core.AskOwners:
			x.m.Ask(e)
		default:
			x.seq++
			j := Job{Seq: x.seq, Effect: e}
			q := core.QueueOf(e)
			if q == (core.Queue{}) {
				x.m.Run(j, x.done(nil))
				continue
			}
			if x.obs.Queued != nil {
				x.obs.Queued(j)
			}
			qu := x.queues[q]
			if qu == nil {
				qu = &queue{}
				x.queues[q] = qu
			}
			qu.jobs = append(qu.jobs, j)
			pumps = append(pumps, q)
		}
		if x.err != nil {
			return
		}
	}
	for _, q := range pumps {
		x.pump(q)
	}
	if err := x.log.CompactIfDue(); err != nil {
		x.err = err
	}
}

// plan writes plan.json when a lease is made and each time it is shed.
func (x *Executor) plan(e core.Effect) error {
	switch e := e.(type) {
	case core.JournalLease:
		_, shed := e.Lease.State.(core.Shed)
		was, known := x.shed[e.Lease.ID]
		x.shed[e.Lease.ID] = shed
		if known && (!shed || was) {
			return nil
		}
		return x.plans.WritePlan(&e.Lease)
	case core.Tombstone:
		if e.Lease != "" {
			delete(x.shed, e.Lease)
			for _, client := range []bool{false, true} {
				q := core.Queue{Lease: e.Lease, Client: client}
				if qu := x.queues[q]; qu != nil && !qu.run && len(qu.jobs) == 0 {
					delete(x.queues, q)
				}
			}
		}
	default:
	}
	return nil
}

// pump starts a queue's head once nothing of it runs. A head decided at an
// epoch that has moved is not started: its Dropped is reduced before the
// next effect of the queue is considered.
func (x *Executor) pump(q core.Queue) {
	qu := x.queues[q]
	if qu == nil || qu.run || len(qu.jobs) == 0 || x.err != nil {
		return
	}
	j := qu.jobs[0]
	qu.jobs = qu.jobs[1:]
	qu.run = true
	if core.Stale(x.st, j.Effect) {
		x.inbox = append(x.inbox, pending{in: core.Dropped{Effect: j.Effect}, free: &q})
		return
	}
	x.m.Run(j, x.done(&q))
}

var errTwice = errors.New("world: an effect answered twice")

// done is the one completion of a running effect.
func (x *Executor) done(q *core.Queue) func(core.Input) {
	answered := false
	return func(in core.Input) {
		if answered {
			x.err = fmt.Errorf("%w: %T", errTwice, in)
			return
		}
		answered = true
		x.inbox = append(x.inbox, pending{in: in, free: q})
		if !x.busy {
			x.busy = true
			x.drain()
		}
	}
}
