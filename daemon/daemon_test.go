package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform/fake"
	"github.com/edoski/lease/wire"
)

// A pg-shaped lease, through the daemon as an agent drives it: get starts
// it (folders, a port, the template's clone, the postmaster in its step's
// unit, ready by its probe, its SysV ids recorded), a second get reuses it,
// stop sheds it (INT and its own grace, the scratch folder gone, the data
// kept), rm deletes it (the recorded ids
// reclaimed, the folder gone), and with nothing supervised and the last
// connection closed the daemon exits.
func TestAPGShapedLeaseFromGetToIdleExit(t *testing.T) {
	r := newRig(t)
	rep := r.ok(r.get("pgish", "major=17"), "get")
	if !strings.HasPrefix(rep.Ready, "started ") {
		t.Errorf("READY=%s, want started", rep.Ready)
	}
	l := r.lease(rep.Lease)
	dir := filepath.Join(string(r.root), string(l.Key))
	pm := r.procs(l.Key, "postgres")
	if len(pm) != 1 || pm[0].Spec.Exe != r.exe("postgres") {
		t.Fatalf("postmasters = %v, want one", pm)
	}
	port := pm[0].Arg("-p")
	if want := "postgres://127.0.0.1:" + port + "/db"; exportOf(rep, "url") != want {
		t.Errorf("url = %q, want %q", exportOf(rep, "url"), want)
	}
	if m, _, ok := r.p.MemberOf(pm[0].H.Pid); !ok || m != (core.LeaseMark{ID: l.ID, Step: "postgres"}) {
		t.Errorf("the postmaster's mark = %v %v, want its lease and step", m, ok)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "cluster", "PG_VERSION")); err != nil {
		t.Errorf("the template was not cloned into the data folder: %v", err)
	}
	if up, ok := l.Runs[4].(core.ProcUp); !ok || len(up.SysV) != 1 || up.SysV[0].Key != int64(pm[0].H.Pid) {
		t.Errorf("postgres run = %#v, want up with the id its kind recorded at ready", l.Runs[4])
	}

	again := r.ok(r.get("pgish", "major=17"), "get again")
	if again.Lease != rep.Lease || again.Ready != "reused" {
		t.Errorf("second get = %s READY=%s, want %s reused", again.Lease, again.Ready, rep.Lease)
	}

	if got := r.ok(r.verb(wire.OpStop, rep.Lease), "stop").Text; got != "SHED="+rep.Lease {
		t.Errorf("stop = %q", got)
	}
	if pm[0].Alive() {
		t.Error("the postmaster outlived its stop")
	}
	kills := r.p.Kills()
	if want := string(l.Key) + "/postgres INT 1m0s"; !slices.Contains(kills, want) {
		t.Errorf("kills = %q, want %q: its own signal and grace", kills, want)
	}
	if _, err := os.Stat(filepath.Join(dir, "scratch")); !os.IsNotExist(err) {
		t.Errorf("the scratch folder outlived the shed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "data", "cluster", "PG_VERSION")); err != nil {
		t.Errorf("the shed took the data: %v", err)
	}

	if got := r.ok(r.verb(wire.OpRm, rep.Lease), "rm").Text; !strings.HasPrefix(got, "REMOVED="+rep.Lease+" FREED=") {
		t.Errorf("rm = %q", got)
	}
	if want := []core.SysVID{{Kind: 'm', Key: int64(pm[0].H.Pid), ID: 7}}; !slices.Equal(r.pg.Reclaimed(), want) {
		t.Errorf("reclaimed %v, want %v", r.pg.Reclaimed(), want)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the lease folder outlived rm: %v", err)
	}
	r.close()
}

// An object-shaped lease: its object starts with the lease's mark, its
// published loopback address passes I8 by the daemon's cache of its
// objects' ports, stop stops it keeping it, rm destroys it and every object
// labelled with the lease, and the daemon then exits.
func TestAnObjectShapedLeaseFromGetToIdleExit(t *testing.T) {
	r := newRig(t)
	rep := r.ok(r.get("objish"), "get")
	if want := fmt.Sprintf("127.0.0.1:%d", objPort); exportOf(rep, "addr.api") != want {
		t.Errorf("addr.api = %q, want %q", exportOf(rep, "addr.api"), want)
	}
	r.ok(r.verb(wire.OpStop, rep.Lease), "stop")
	r.ok(r.verb(wire.OpRm, rep.Lease), "rm")
	want := []string{"start ctr", "stop ctr", "destroy ctr", "destroy lease"}
	if got := r.obj.Events(); !slices.Equal(got, want) {
		t.Errorf("the engine was asked %q, want %q", got, want)
	}
	r.close()
}

// READY says how the lease became ready, as the core decided it: reused
// only when it was ready and nothing started for the get; started when a
// job's inputs changed and it ran again, and when a shed lease resumed.
func TestReadySaysReusedOnlyWhenNothingStarted(t *testing.T) {
	r := newRig(t)
	co := t.TempDir()
	toml := "lease = 1\n[recipe.dev]\n[[recipe.dev.step]]\njob = \"build\"\nrun = [\"build\"]\ninputs = [\"src.txt\"]\n[[recipe.dev.step]]\nproc = \"web\"\nrun = [\"web\"]\n"
	for name, body := range map[string]string{"lease.toml": toml, "src.txt": "one"} {
		if err := os.WriteFile(filepath.Join(co, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(r.bin, "build"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.p.Program(r.exe("build"), func(p *fake.Proc) { p.Exit(0) })
	var id string
	get := func(target string) string {
		t.Helper()
		ctx := r.ctx()
		ctx.Cwd, ctx.Checkout, ctx.File, ctx.PATH = co, co, filepath.Join(co, "lease.toml"), r.bin+":/usr/bin:/bin"
		ctx.Bytes = []byte(toml)
		rep := r.ok(r.do(wire.Request{Op: wire.OpGet, Owner: r.owner, Target: target, Ctx: ctx}), "get "+target)
		id = rep.Lease
		return strings.Fields(rep.Ready)[0]
	}
	if got := get("dev"); got != "started" {
		t.Errorf("first get: READY=%s, want started", got)
	}
	if got := get("dev"); got != "reused" {
		t.Errorf("second get: READY=%s, want reused", got)
	}
	if got := get(id); got != "reused" {
		t.Errorf("get by id: READY=%s, want reused", got)
	}
	if err := os.WriteFile(filepath.Join(co, "src.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := get("dev"); got != "started" {
		t.Errorf("get after its job's inputs changed: READY=%s, want started: the job ran again", got)
	}
	r.ok(r.verb(wire.OpStop, id), "stop")
	if got := get("dev"); got != "started" {
		t.Errorf("get of the shed lease: READY=%s, want started", got)
	}
	r.ok(r.verb(wire.OpRm, id), "rm")
	r.close()
}
