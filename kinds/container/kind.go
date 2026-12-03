package container

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/probe"
	"github.com/edoski/lease/world"
)

// KindName is the kind's name: `lease get container`, `{ use = "container" }`.
const KindName = "container"

// Kind is the `container` kind over one platform's driver.
type Kind struct {
	Driver Driver
	// NoEngine: the driver's engine is not installed on this machine. A
	// request is unsatisfiable and a start fails; nothing of it runs, so a
	// stop, a destroy and a scan find nothing.
	NoEngine bool
	Platform string // the default platform: linux/arm64 on the Mac, the host's on Linux
	// CPUs and Memory size a container whose request names none (machine
	// config's [container] on the Mac, recorded in Resolved); zero and "":
	// the engine's own, unlimited on Docker.
	CPUs   int
	Memory string
	// Fallback: when the published loopback port does not answer at first
	// ready, serve on the container's own address with a WARN (the Mac).
	Fallback bool
	// Dial reaches a container's ports; nil is a net.Dialer.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (k Kind) Name() string { return KindName }

// DriverName is the name its object steps carry (core.Object.Driver).
func (k Kind) DriverName() string { return k.Driver.Name() }

// noEngine is the cause of a start or request on a machine without the
// engine.
const noEngine = "no container engine on this machine"

func refuse(c core.CauseKind, f string, a ...any) error {
	return &kind.Failed{Cause: core.Cause{Kind: c, Line: fmt.Sprintf(f, a...)}}
}

// badParams refuses a need's params at Lower.
func badParams(f string, a ...any) *core.Refusal {
	return core.Refuse(core.ClassRefused, "bad params: "+f, a...)
}

var (
	portName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	envName  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	platform = regexp.MustCompile(`^linux/[a-z0-9]+(/[a-z0-9]+)?$`)
	memory   = regexp.MustCompile(`^([0-9]+)([kKmMgGtT])$`)
)

var known = []string{"image", "build", "platform", "cmd", "env", "ports", "data", "cpus", "memory", "ready", "ready_within"}

// exact are the params the plan must resolve to as asked (I9).
var exact = []string{"image", "platform", "cpus", "memory"}

// Lower turns a need's params into the container lease's plan: scratch, a
// data folder if asked, one band port per published port, and the object.
// It pulls a named image once, with --platform, and freezes its digest. A
// build's relative context lives in the requester's checkout. A request it
// cannot plan is refused: bad params, or unsatisfiable when the engine has
// no such image or the machine no engine.
func (k Kind) Lower(ctx context.Context, params map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	if k.NoEngine {
		return kind.Lowered{}, &core.Refusal{Class: core.ClassUnsatisfiable, Cause: noEngine, Next: "lease setup container"}
	}
	raw, _ := json.Marshal(params) // decoded from JSON or k=v words: it cannot fail
	return k.lower(ctx, raw, m)
}

// lower is Lower on the params' canonical JSON, decoded with its numbers
// whole.
func (k Kind) lower(ctx context.Context, raw []byte, m kind.Machine) (kind.Lowered, *core.Refusal) {
	checkout := m.Checkout
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var p map[string]any
	if err := dec.Decode(&p); err != nil {
		return kind.Lowered{}, badParams("container params: %v", err)
	}
	for key := range p {
		if !slices.Contains(known, key) {
			return kind.Lowered{}, badParams("container takes no %s", key)
		}
	}
	s := Spec{Platform: k.Platform}
	resolved := map[string]string{}

	if v, ok := p["platform"]; ok {
		s.Platform, _ = v.(string)
	}
	if !platform.MatchString(s.Platform) {
		return kind.Lowered{}, badParams("platform %q: want linux/<arch>[/<variant>]", s.Platform)
	}
	resolved["platform"] = s.Platform

	image, hasImage := p["image"].(string)
	build, hasBuild := p["build"].(map[string]any)
	switch {
	case hasImage == hasBuild:
		return kind.Lowered{}, badParams("container needs exactly one of image and build")
	case hasImage:
		pinned, err := k.Driver.Resolve(ctx, image, s.Platform)
		if err != nil {
			return kind.Lowered{}, core.Refuse(core.ClassUnsatisfiable, "image %s for %s: %v", image, s.Platform, err)
		}
		s.Image = pinned
		resolved["image"] = image
		resolved["digest"] = pinned[strings.LastIndexByte(pinned, '@')+1:]
	default:
		b, rf := buildOf(build, checkout)
		if rf != nil {
			return kind.Lowered{}, rf
		}
		s.Build = b
		resolved["build"] = b.Context
	}

	if v, ok := p["cmd"]; ok {
		cmd, ok := strs(v)
		if !ok {
			return kind.Lowered{}, badParams("cmd: want a list of strings")
		}
		s.Cmd = cmd
	}
	if v, ok := p["env"]; ok {
		m, ok := v.(map[string]any)
		if !ok {
			return kind.Lowered{}, badParams("env: want a table of strings")
		}
		for name, val := range m {
			str, ok := val.(string)
			if !ok || !envName.MatchString(name) {
				return kind.Lowered{}, badParams("env %s: want a name and a string", name)
			}
			s.Env = append(s.Env, name+"="+str)
		}
		slices.Sort(s.Env)
	}
	if v, ok := p["ports"]; ok {
		m, ok := v.(map[string]any)
		if !ok {
			return kind.Lowered{}, badParams("ports: want { <name> = <container port> }")
		}
		for name, val := range m {
			n, err := whole(val)
			if !portName.MatchString(name) || err != nil || n < 1 || n > 65535 {
				return kind.Lowered{}, badParams("port %s: want a name and a port from 1 to 65535", name)
			}
			s.Ports = append(s.Ports, Port{Name: name, Host: "${port." + name + "}", Container: uint16(n)})
		}
		slices.SortFunc(s.Ports, func(a, b Port) int { return strings.Compare(a.Name, b.Name) })
	}
	if v, ok := p["data"]; ok {
		path, ok := v.(string)
		if !ok || !strings.HasPrefix(path, "/") {
			return kind.Lowered{}, badParams("data: want an absolute path inside the container")
		}
		s.Data = &Mount{Host: "${dir.data}", Path: path}
	}

	s.CPUs = k.CPUs
	if v, ok := p["cpus"]; ok {
		n, err := whole(v)
		if err != nil || n < 1 {
			return kind.Lowered{}, badParams("cpus: want a whole number of CPUs")
		}
		s.CPUs = int(n)
	}
	if s.CPUs > 0 {
		resolved["cpus"] = strconv.Itoa(s.CPUs)
	}
	mem := k.Memory
	if v, ok := p["memory"]; ok {
		mem, _ = v.(string)
		if mem == "" {
			return kind.Lowered{}, badParams("memory: want a size such as 512M or 4G")
		}
	}
	if mem != "" {
		mib, err := MiB(mem)
		if err != nil {
			return kind.Lowered{}, badParams("memory %q: %v", mem, err)
		}
		s.MemoryMiB = mib
		resolved["memory"] = mem
	}

	within := core.DefaultReadyWithin
	if v, ok := p["ready_within"]; ok {
		n, err := whole(v)
		if err != nil || n < 1 || n > 3600 {
			return kind.Lowered{}, badParams("ready_within: want 1 to 3600 seconds")
		}
		within = core.Seconds(n)
	}
	if v, ok := p["ready"]; ok {
		s.Ready, _ = v.(string)
		if _, _, err := probeOf(s); err != nil {
			return kind.Lowered{}, badParams("ready: %v", err)
		}
	}

	spec, _ := json.Marshal(s) // strings, numbers and lists of them: it cannot fail
	plan := core.FrozenPlan{Root: m.Root, Resolved: resolved, Steps: []core.Step{core.Dir{Name: "scratch", Class: core.Scratch}}}
	if s.Data != nil {
		plan.Steps = append(plan.Steps, core.Dir{Name: "data", Class: core.Data})
	}
	for _, port := range s.Ports {
		plan.Steps = append(plan.Steps, core.Port{Name: port.Name})
		plan.Exports = append(plan.Exports, core.Export{Key: "addr." + port.Name, Value: core.Word("${out.addr." + port.Name + "}")})
	}
	plan.Steps = append(plan.Steps, core.Object{Name: Step, Driver: k.Driver.Name(), Spec: spec, ReadyWithin: within})
	plan.Exports = append(plan.Exports, core.Export{Key: "id", Value: "${out.id}"})
	return kind.Lowered{Plan: plan, Ident: KindName + " " + string(raw), Asked: kind.Asked(p, exact...)}, nil
}

func buildOf(b map[string]any, checkout core.AbsPath) (*Build, *core.Refusal) {
	for key := range b {
		if key != "context" && key != "file" {
			return nil, badParams("build takes no %s", key)
		}
	}
	ctxDir, _ := b["context"].(string)
	if ctxDir == "" {
		return nil, badParams("build: want a context")
	}
	if !filepath.IsAbs(ctxDir) {
		if checkout == "" {
			return nil, badParams("build: context %s is relative and there is no checkout", ctxDir)
		}
		ctxDir = filepath.Join(string(checkout), ctxDir)
	}
	out := &Build{Context: filepath.Clean(ctxDir)}
	if f, ok := b["file"].(string); ok && f != "" {
		if !filepath.IsAbs(f) {
			f = filepath.Join(out.Context, f)
		}
		out.File = filepath.Clean(f)
	}
	return out, nil
}

// MiB reads a size in binary units (512M, 4G) as whole MiB.
func MiB(s string) (int64, error) {
	m := memory.FindStringSubmatch(s)
	if m == nil {
		return 0, errors.New("want a number and one of K, M, G, T")
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || n == 0 {
		return 0, errors.New("want a positive size")
	}
	shift := map[byte]uint{'k': 10, 'm': 20, 'g': 30, 't': 40}[strings.ToLower(m[2])[0]]
	if n > (1<<62)>>shift {
		return 0, errors.New("too large")
	}
	b := n << shift
	if b%(1<<20) != 0 {
		return 0, errors.New("not a whole number of MiB")
	}
	return b >> 20, nil
}

func whole(v any) (int64, error) {
	switch v := v.(type) {
	case json.Number:
		return strconv.ParseInt(string(v), 10, 64)
	case string:
		return strconv.ParseInt(v, 10, 64)
	}
	return 0, errors.New("not a number")
}

func strs(v any) ([]string, bool) {
	l, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(l))
	for i, x := range l {
		if out[i], ok = x.(string); !ok {
			return nil, false
		}
	}
	return out, true
}

// probeOf names the port a spec's ready probe reaches and its HTTP path
// ("" for TCP). With no probe, every published port is reached by TCP.
func probeOf(s Spec) (*Port, string, error) {
	if s.Ready == "" {
		return nil, "", nil
	}
	how, rest, _ := strings.Cut(s.Ready, ":")
	name, path := rest, ""
	switch how {
	case "tcp":
	case "http":
		var slash bool
		name, path, slash = strings.Cut(rest, "/")
		path = "/" + path
		if !slash {
			path = "/"
		}
	default:
		return nil, "", fmt.Errorf("%q: want tcp:<port> or http:<port>/<path>", s.Ready)
	}
	for i := range s.Ports {
		if s.Ports[i].Name == name {
			return &s.Ports[i], path, nil
		}
	}
	return nil, "", fmt.Errorf("%q names no port", s.Ready)
}

// StartObject brings the object up for a StartStep: create (idempotent by
// mark), the exact sizes checked against what the engine recorded (I9),
// readiness on the container's own address within ctx, then one probe of
// each published loopback port. A port that does not answer there falls
// back to the container's address with a WARN when the Kind allows, else
// fails. A failed start, its create included, stops what carries the mark,
// and carries the object's last log lines.
func (k Kind) StartObject(ctx context.Context, key core.Key, m core.LeaseMark, raw []byte) (core.ObjectUp, *kind.Failed) {
	if k.NoEngine {
		return core.ObjectUp{}, &kind.Failed{Cause: core.Cause{Kind: core.KindToolchain, Line: noEngine, Next: "lease setup container"}}
	}
	var s Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return core.ObjectUp{}, &kind.Failed{Cause: core.Cause{Kind: core.KindJob, Line: "object spec: " + err.Error()}}
	}
	h, err := k.Driver.Create(ctx, key, m, s)
	var up core.ObjectUp
	if err == nil {
		up, err = k.serve(ctx, key, m, s, h)
	}
	if err == nil {
		return up, nil
	}
	// a create cut short by its bound may still have left a running object
	stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	f := &kind.Failed{Cause: core.Cause{Kind: core.KindJob, Line: err.Error()}}
	if errors.As(err, &f) {
		f.Tail, _ = k.Driver.Logs(stop, key, m, 8)
	}
	if serr := k.Driver.Stop(stop, key, m); serr != nil {
		f.Cause.Line += "; and its stop: " + serr.Error()
	}
	return core.ObjectUp{}, f
}

func (k Kind) serve(ctx context.Context, key core.Key, m core.LeaseMark, s Spec, h core.DriverHandle) (core.ObjectUp, error) {
	o, err := k.running(ctx, key, m)
	if err != nil {
		return core.ObjectUp{}, err
	}
	if s.CPUs > 0 && o.CPUs != s.CPUs {
		return core.ObjectUp{}, refuse(core.KindMismatch, "%s has %d CPUs, %d asked", o.Name, o.CPUs, s.CPUs)
	}
	if s.MemoryMiB > 0 && o.MemoryB != s.MemoryMiB<<20 {
		return core.ObjectUp{}, refuse(core.KindMismatch, "%s has %d bytes of memory, %d MiB asked", o.Name, o.MemoryB, s.MemoryMiB)
	}
	own := func(p Port) string { return netip.AddrPortFrom(o.IP, p.Container).String() }
	loop := func(p Port) (string, error) {
		n, err := p.HostPort()
		return netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), n).String(), err
	}
	for _, p := range s.Ports {
		if _, err := loop(p); err != nil {
			return core.ObjectUp{}, err
		}
	}

	// Ready: every port answers on the container's own address, the probe's
	// by its HTTP path when it has one.
	probe, path, _ := probeOf(s)
	pathOf := func(p Port) string {
		if probe != nil && probe.Name == p.Name {
			return path
		}
		return ""
	}
	for _, p := range s.Ports {
		addr := own(p)
		if !o.IP.IsValid() {
			addr, _ = loop(p)
		}
		if err := k.wait(ctx, key, m, addr, pathOf(p)); err != nil {
			return core.ObjectUp{}, err
		}
	}

	// One probe of each published port; the container's address for its
	// life if loopback publishing fails.
	up := core.ObjectUp{H: h, Running: true, Out: map[string]string{"id": o.Name}}
	for _, p := range s.Ports {
		addr, _ := loop(p)
		err := k.answers(ctx, addr, pathOf(p))
		switch {
		case err == nil:
			up.Out["addr."+p.Name] = addr
		case k.Fallback && o.IP.IsValid():
			up.Out["addr."+p.Name] = own(p)
			up.Warn = fmt.Sprintf("%s serves on its container address %s (localhost publishing failed on this Mac)", m.ID, o.IP)
		default:
			return core.ObjectUp{}, refuse(core.KindProbe, "%s: published port %s does not answer: %v", o.Name, addr, err)
		}
	}
	return up, nil
}

// running reads the object after its create, which returns once the engine
// runs it (Apple: 60 of 60 reads under six parallel creates).
func (k Kind) running(ctx context.Context, key core.Key, m core.LeaseMark) (Object, error) {
	o, ok, err := k.Driver.Observe(ctx, key, m)
	switch {
	case err != nil:
		return o, err
	case !ok:
		return o, refuse(core.KindExit, "%s is gone after its create", Name(key, m.Step))
	case !o.Running:
		return o, refuse(core.KindExit, "%s exited after its create", Name(key, m.Step))
	}
	return o, nil
}

func (k Kind) dial(ctx context.Context, addr string) (net.Conn, error) {
	if k.Dial != nil {
		return k.Dial(ctx, "tcp", addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

// wait polls addr until it answers, the object stops running, or ctx ends.
func (k Kind) wait(ctx context.Context, key core.Key, m core.LeaseMark, addr, path string) error {
	checked := time.Now()
	for {
		err := k.answers(ctx, addr, path)
		if err == nil {
			return nil
		}
		if time.Since(checked) >= time.Second {
			if _, err := k.running(ctx, key, m); err != nil {
				return err
			}
			checked = time.Now()
		}
		select {
		case <-ctx.Done():
			return refuse(core.KindNotReady, "%s: %s does not answer: %v", Name(key, m.Step), addr, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// answers: an HTTP GET of path gets a 2xx or 3xx, or, for TCP, the connection
// stays open, or sends, for 300 ms. A forwarder whose own connection to the
// container failed accepts and then closes at once ("No route to host").
func (k Kind) answers(ctx context.Context, addr, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if path != "" {
		conn, err := k.dial(ctx, addr)
		if err != nil {
			return err
		}
		code, err := probe.Status(ctx, conn, addr, path)
		if err != nil {
			return err
		}
		if code >= 400 {
			return fmt.Errorf("HTTP %d", code)
		}
		return nil
	}
	conn, err := k.dial(ctx, addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	_, err = conn.Read(make([]byte, 1))
	if err == nil {
		return nil
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return nil
	}
	if errors.Is(err, io.EOF) {
		return errors.New("closed at once")
	}
	return err
}

// StopObject is a StopStep's object stop: the object is kept, its data with
// it.
func (k Kind) StopObject(ctx context.Context, key core.Key, m core.LeaseMark) error {
	if k.NoEngine {
		return nil
	}
	return k.Driver.Stop(ctx, key, m)
}

// DestroyObject is a DeleteStep's object removal, by reread label.
func (k Kind) DestroyObject(ctx context.Context, key core.Key, m core.LeaseMark) error {
	if k.NoEngine {
		return nil
	}
	return k.Driver.Destroy(ctx, key, m)
}

// DestroyLease is RemoveLease's part: every object named for key whose label
// names the lease id, each destroyed by its reread label.
func (k Kind) DestroyLease(ctx context.Context, key core.Key, id core.LeaseID) error {
	if k.NoEngine {
		return nil
	}
	objs, err := k.Driver.List(ctx, true)
	if err != nil {
		return err
	}
	for _, o := range objs {
		k2, step, named := ParseName(o.Name)
		m, marked := o.Mark()
		if !named || !marked || k2 != key || m.ID != id || m.Step != step {
			continue
		}
		if err := k.Driver.Destroy(ctx, key, m); err != nil {
			return err
		}
	}
	return nil
}

// Leftovers adds every running labelled object to a reconcile scan
// (docs/world.md): its lease key and its step, from its name, when its label
// carries a mark of that key's lease and step. Leaving one out would restart it at the next
// use.
func (k Kind) Leftovers(ctx context.Context, in world.Leftovers) (world.Leftovers, error) {
	if k.NoEngine {
		return in, nil
	}
	objs, err := k.Driver.List(ctx, false)
	if err != nil {
		return in, err
	}
	out := world.Leftovers{Leases: map[core.Key][]string{}, Calls: slices.Clone(in.Calls)}
	for key, steps := range in.Leases {
		out.Leases[key] = slices.Clone(steps)
	}
	for _, o := range objs {
		key, step, named := ParseName(o.Name)
		m, marked := o.Mark()
		if !o.Running || !named || !marked || m.Step != step || !strings.HasSuffix(string(m.ID), "-"+string(key)) {
			continue
		}
		if !slices.Contains(out.Leases[key], step) {
			out.Leases[key] = append(out.Leases[key], step)
		}
	}
	return out, nil
}

// Owner names the mark of the running labelled object serving addr: a
// published loopback port, or any port of the object's own address (I8).
func (k Kind) Owner(ctx context.Context, addr netip.AddrPort) (core.LeaseMark, bool, error) {
	objs, err := k.Driver.List(ctx, false)
	if err != nil {
		return core.LeaseMark{}, false, err
	}
	for _, o := range objs {
		m, ok := o.Mark()
		if !ok || !o.Running {
			continue
		}
		if o.IP.IsValid() && o.IP == addr.Addr() {
			return m, true, nil
		}
		for _, p := range o.Ports {
			if p.Host.Port() == addr.Port() && addr.Addr().IsLoopback() && (p.Host.Addr() == addr.Addr() || p.Host.Addr().IsUnspecified()) {
				return m, true, nil
			}
		}
	}
	return core.LeaseMark{}, false, nil
}
