// Package kind is provider/1 (docs/design.md §5.1): what a compiled-in kind
// implements, and the registry the daemon dispatches on. A kind lowers a
// request's params into a plan of the core's steps; the capabilities below
// are the runtime behaviour of its own steps, each found by type assertion
// when the kind is registered. The daemon names no kind: cmd/lease builds
// them and hands them over.
package kind

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/world"
)

// Kind is one compiled-in kind: `lease get <name> k=v…`, or a recipe's
// `{ use = "<name>", … }`.
type Kind interface {
	Name() string
	// Lower turns a request's params into the lease's plan, once, at get:
	// JSON values from a recipe or a need, strings from the CLI's words. A
	// request it cannot plan is refused: bad params, or unsatisfiable when
	// the machine cannot give it.
	Lower(ctx context.Context, params map[string]any, m Machine) (Lowered, *core.Refusal)
}

// Machine is what Lower reads besides the params: the machine and the
// requester's frozen context. Look and Inputs are the only I/O.
type Machine struct {
	Root        core.AbsPath                            // the lease root; a lease's folder is <Root>/<key>
	SocketLimit int                                     // the platform's longest socket path
	PATH        string                                  // the caller's
	Checkout    core.AbsPath                            // the requester's git top level; "" for a bare `lease get`
	Family      string                                  // the recipe that asks, "<repo>#<recipe>.<alias>"; "" for a bare request
	Look        func(name string) (core.AbsPath, error) // a program on PATH (I10)
	Inputs      func(globs []string) (core.Hash, error) // the bytes the globs match in Checkout
}

// Lowered is a request's plan, its identity, and the exact fields asked:
// each must equal the plan's Resolved value of the same name, or the core
// refuses the lease as a mismatch (I9).
type Lowered struct {
	Plan  core.FrozenPlan
	Ident string
	Asked map[string]string
}

// Asked is the exact fields of params, each as the text its Resolved value
// is compared with: a list sorted and joined by commas.
func Asked(params map[string]any, exact ...string) map[string]string {
	asked := map[string]string{}
	for _, f := range exact {
		switch v := params[f].(type) {
		case nil:
		case string:
			asked[f] = v
		case int64:
			asked[f] = strconv.FormatInt(v, 10)
		case []any:
			var parts []string
			for _, x := range v {
				parts = append(parts, fmt.Sprint(x))
			}
			sort.Strings(parts)
			asked[f] = strings.Join(parts, ",")
		default:
			asked[f] = fmt.Sprint(v)
		}
	}
	return asked
}

// Failed is a start of a kind's step that failed: the cause the core
// records, and the last lines its log holds.
type Failed struct {
	Cause core.Cause
	Tail  []string
}

func (f *Failed) Error() string { return string(f.Cause.Kind) + ": " + f.Cause.Line }

// Templates is a kind whose plans hold core.Template steps of its name.
type Templates interface {
	// StartTemplate brings the step's clone into its folder, building the
	// template in the step's unit when none is stored, bounded by ctx. env
	// is the step's environment.
	StartTemplate(ctx context.Context, k core.Key, t core.Template, env []string) (core.Cloned, *Failed)
	// StopTemplate stops what a build of the step runs. An error: some of
	// it may still run.
	StopTemplate(k core.Key, t core.Template) error
}

// Objects is a kind whose plans hold core.Object steps of its driver.
type Objects interface {
	DriverName() string // core.Object.Driver of its steps
	StartObject(ctx context.Context, k core.Key, m core.LeaseMark, spec []byte) (core.ObjectUp, *Failed)
	StopObject(ctx context.Context, k core.Key, m core.LeaseMark) error    // keeps it and its data
	DestroyObject(ctx context.Context, k core.Key, m core.LeaseMark) error // by its reread label (I3)
	DestroyLease(ctx context.Context, k core.Key, id core.LeaseID) error   // every object labelled with the lease
	// Leftovers adds the running objects of the scan's leases to it
	// (docs/world.md).
	Leftovers(ctx context.Context, in world.Leftovers) (world.Leftovers, error)
}

// AtReady is a kind whose procs make OS objects that a KILL leaves behind.
type AtReady interface {
	// AtReady records, at the ready of p, spawned as pid in the lease
	// folder dir, the ids p made; nil for a proc that makes none.
	AtReady(p core.Proc, dir core.AbsPath, pid int) ([]core.SysVID, error)
	// Reclaim removes the recorded ids a killed pid left, each by verified
	// identity (I3), once no process of its step is left.
	Reclaim(pid int, ids []core.SysVID) error
}

// Inert is an Objects kind whose objects run nothing (a folder): an up one
// keeps no daemon alive, and its owner is asked at the next activation.
type Inert interface{ Inert() bool }

// Namer is a kind that names its lease from its params when the request
// names none, so one owner's requests for two different things are two
// leases; the kind's own name otherwise.
type Namer interface {
	DefaultName(params map[string]any) string
}

// Registry is the compiled-in kinds by name, and their capabilities.
type Registry struct {
	kinds     map[string]Kind
	templates map[string]Templates // by kind name
	objects   map[string]Objects   // by driver name
	atReady   map[string]AtReady   // by kind name
	inert     map[string]bool      // by driver name
}

// New registers ks, refusing two kinds of one name or two of one driver.
func New(ks ...Kind) (*Registry, error) {
	r := &Registry{kinds: map[string]Kind{}, templates: map[string]Templates{}, objects: map[string]Objects{}, atReady: map[string]AtReady{}, inert: map[string]bool{}}
	for _, k := range ks {
		name := k.Name()
		if _, dup := r.kinds[name]; dup || name == "" {
			return nil, fmt.Errorf("kind %q registered twice, or unnamed", name)
		}
		r.kinds[name] = k
		if t, ok := k.(Templates); ok {
			r.templates[name] = t
		}
		if o, ok := k.(Objects); ok {
			if _, dup := r.objects[o.DriverName()]; dup {
				return nil, fmt.Errorf("driver %q of kind %s registered twice", o.DriverName(), name)
			}
			r.objects[o.DriverName()] = o
			if i, ok := k.(Inert); ok && i.Inert() {
				r.inert[o.DriverName()] = true
			}
		}
		if a, ok := k.(AtReady); ok {
			r.atReady[name] = a
		}
	}
	return r, nil
}

// Kind is the kind of that name.
func (r *Registry) Kind(name string) (Kind, bool) { k, ok := r.kinds[name]; return k, ok }

// Names is every kind's name, sorted.
func (r *Registry) Names() []string { return slices.Sorted(maps.Keys(r.kinds)) }

// Templates is the kind that runs a core.Template of that Kind.
func (r *Registry) Templates(kind string) (Templates, bool) { t, ok := r.templates[kind]; return t, ok }

// Objects is the kind that runs a core.Object of that Driver.
func (r *Registry) Objects(driver string) (Objects, bool) { o, ok := r.objects[driver]; return o, ok }

// EveryObjects is every kind with objects, by driver name.
func (r *Registry) EveryObjects() []Objects {
	var out []Objects
	for _, d := range slices.Sorted(maps.Keys(r.objects)) {
		out = append(out, r.objects[d])
	}
	return out
}

// Inert: the objects of that driver run nothing.
func (r *Registry) Inert(driver string) bool { return r.inert[driver] }

// DefaultName is the name a request of that kind with params gets when it
// names none.
func (r *Registry) DefaultName(name string, params map[string]any) string {
	if n, ok := r.kinds[name].(Namer); ok {
		if d := n.DefaultName(params); d != "" {
			return d
		}
	}
	return name
}

// AtReady is the kind with an at-ready record of that name.
func (r *Registry) AtReady(kind string) (AtReady, bool) { a, ok := r.atReady[kind]; return a, ok }
