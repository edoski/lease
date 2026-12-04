// Package container is the `container` kind of docs/design.md §5.1: a generic
// Linux container, one driver per platform (container/apple on the Mac,
// container/docker on Linux). The kind lowers a need's params into a plan
// whose one object step a driver makes; it is a kind.Objects, whose methods
// the daemon calls for that step. A driver destroys only an object whose
// label it has just reread (core.Labelled, I3).
package container

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
)

// Step is the name of a container lease's object step: its mark is
// "<id>/ctr", its name and built-image tag "lease-<key>-ctr".
const Step = "ctr"

// LabelMark is the label key of the mark; LabelSpec carries the spec's hash,
// so a create over an object made from the same spec keeps it.
const (
	LabelMark = "lease.mark"
	LabelSpec = "lease.spec"
)

// Spec is an object step's spec, frozen at Lower. Host ports and the data
// folder are templates (${port.<name>}, ${dir.data}) that the core expands
// before the start.
type Spec struct {
	Image     string   `json:"image,omitempty"` // repo@sha256:…, frozen at Lower; empty when built
	Build     *Build   `json:"build,omitempty"`
	Platform  string   `json:"platform"`
	Cmd       []string `json:"cmd,omitempty"`
	Env       []string `json:"env,omitempty"` // KEY=VALUE, sorted
	Ports     []Port   `json:"ports,omitempty"`
	Data      *Mount   `json:"data,omitempty"`
	CPUs      int      `json:"cpus,omitempty"`       // 0: the engine's own (Docker: unlimited)
	MemoryMiB int64    `json:"memory_mib,omitempty"` // 0: the engine's own
	Ready     string   `json:"ready,omitempty"`      // "", "tcp:<port>" or "http:<port>/<path>"
}

// Build is an image built from a context, tagged with the object's name.
type Build struct {
	Context string `json:"context"` // absolute
	File    string `json:"file,omitempty"`
}

// Port publishes Container on 127.0.0.1:Host.
type Port struct {
	Name      string `json:"name"`
	Host      string `json:"host"` // ${port.<name>} until expanded
	Container uint16 `json:"container"`
}

// Mount bind-mounts the lease's data folder at Path.
type Mount struct {
	Host string `json:"host"` // ${dir.data} until expanded
	Path string `json:"path"`
}

// Name is an object's name and built-image tag: lease-<key>-<step>.
func Name(k core.Key, step string) string { return "lease-" + string(k) + "-" + step }

// ParseName reads a key and step back from an object's name.
func ParseName(name string) (core.Key, string, bool) {
	rest, ok := strings.CutPrefix(name, "lease-")
	if !ok || len(rest) < 7 || rest[5] != '-' {
		return "", "", false
	}
	return core.Key(rest[:5]), rest[6:], true
}

// ParseMark reads the mark core.MarkLabel wrote: "<id>/<step>".
func ParseMark(label string) (core.LeaseMark, bool) {
	i := strings.LastIndexByte(label, '/')
	if i <= 0 || i == len(label)-1 {
		return core.LeaseMark{}, false
	}
	return core.LeaseMark{ID: core.LeaseID(label[:i]), Step: label[i+1:]}, true
}

// Object is what an engine shows of one object.
type Object struct {
	Name    string
	Labels  map[string]string
	Running bool
	IP      netip.Addr // its own address on the engine's network; invalid while stopped
	Ports   []Published
	CPUs    int   // as the engine records it; 0: unlimited
	MemoryB int64 // as the engine records it; 0: unlimited
}

// Published is one published port as the engine records it.
type Published struct {
	Host      netip.AddrPort
	Container uint16
}

// Mark is the object's mark label, parsed.
func (o Object) Mark() (core.LeaseMark, bool) { return ParseMark(o.Labels[LabelMark]) }

// Carries rereads the object's label against m (I3): the only test before
// a driver stops, replaces or destroys an object.
func (o Object) Carries(m core.LeaseMark) bool {
	v, ok := o.Labels[LabelMark]
	return ok && core.Labelled(m, LabelMark+"="+v)
}

// Action is what a create does with the object of its name (Decide).
type Action uint8

const (
	Make    Action = iota + 1 // none is there: make it
	Keep                      // made from this spec and running: nothing to do
	Start                     // made from this spec and stopped: start it
	Replace                   // made from another spec: remove it, then make it
)

// Decide is a create's decision over what the engine shows of the object's
// name (I3): an object of that name without the mark is refused and left
// alone; one carrying it is kept when made from the same spec, so a create
// retried after a crash never makes a second one, and replaced otherwise.
func Decide(o Object, found bool, m core.LeaseMark, s Spec) (Action, error) {
	switch {
	case !found:
		return Make, nil
	case !o.Carries(m):
		return 0, fmt.Errorf("%s exists without the mark %s: left alone", o.Name, core.MarkLabel(m))
	case o.Labels[LabelSpec] != SpecHash(s):
		return Replace, nil
	case o.Running:
		return Keep, nil
	}
	return Start, nil
}

// Driver is one engine. Every call names the object by the lease's key and
// mark; a destroy rereads the label in the same call and spares any object
// whose label is not the mark (I3). Missing objects are not errors.
type Driver interface {
	Name() string
	Version() int
	// Resolve pulls ref for platform and returns the image to run, pinned:
	// repo@sha256:….
	Resolve(ctx context.Context, ref, platform string) (string, error)
	// Create makes the object carrying m, or keeps the one already carrying
	// it when it was made from the same spec, starting it if stopped: a
	// create retried after a crash never makes a second one. Another spec's
	// object of that mark is replaced. An object of that name without the
	// mark is refused, never touched.
	Create(ctx context.Context, k core.Key, m core.LeaseMark, s Spec) (core.DriverHandle, error)
	// Observe reads the object; ok is false when no object of that name
	// carries the mark.
	Observe(ctx context.Context, k core.Key, m core.LeaseMark) (Object, bool, error)
	// Stop stops the object carrying m, keeping it.
	Stop(ctx context.Context, k core.Key, m core.LeaseMark) error
	// Destroy removes the object carrying m, its anonymous volumes and the
	// image built for it; never a pulled image.
	Destroy(ctx context.Context, k core.Key, m core.LeaseMark) error
	// List is every object carrying a mark label; with all false, only the
	// running ones, read without starting anything: an engine that is down
	// or not installed runs none.
	List(ctx context.Context, all bool) ([]Object, error)
	// Logs is the last n lines the object carrying m wrote.
	Logs(ctx context.Context, k core.Key, m core.LeaseMark, n int) ([]string, error)
}

// Handle is the journaled handle of a driver's object.
func Handle(d Driver, k core.Key, step string) core.DriverHandle {
	return core.DriverHandle{Driver: d.Name(), Version: d.Version(), Ref: Name(k, step)}
}

// Repo drops a reference's tag and digest: what a pinned image is named by.
func Repo(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndexByte(ref, ':'); i > strings.LastIndexByte(ref, '/') {
		ref = ref[:i]
	}
	return ref
}

// SpecHash is the LabelSpec value of an object made from s.
func SpecHash(s Spec) string {
	b, _ := json.Marshal(s)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

// HostPort reads an expanded Port.Host.
func (p Port) HostPort() (uint16, error) {
	n, err := strconv.ParseUint(p.Host, 10, 16)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("port %s: host port %q is not expanded", p.Name, p.Host)
	}
	return uint16(n), nil
}
