package container

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/world"
)

// fake is a driver over a fixed list of objects.
type fake struct {
	objs      []Object
	destroyed []string
}

func (f *fake) Name() string { return "fake" }
func (f *fake) Version() int { return 1 }
func (f *fake) Resolve(_ context.Context, ref, platform string) (string, error) {
	return Repo(ref) + "@sha256:abc", nil
}
func (f *fake) Create(context.Context, core.Key, core.LeaseMark, Spec) (core.DriverHandle, error) {
	return core.DriverHandle{}, nil
}
func (f *fake) Observe(context.Context, core.Key, core.LeaseMark) (Object, bool, error) {
	return Object{}, false, nil
}
func (f *fake) Stop(context.Context, core.Key, core.LeaseMark) error { return nil }
func (f *fake) Destroy(_ context.Context, k core.Key, m core.LeaseMark) error {
	f.destroyed = append(f.destroyed, Name(k, m.Step))
	return nil
}
func (f *fake) List(_ context.Context, all bool) ([]Object, error) {
	if all {
		return f.objs, nil
	}
	var running []Object
	for _, o := range f.objs {
		if o.Running {
			running = append(running, o)
		}
	}
	return running, nil
}
func (f *fake) Logs(context.Context, core.Key, core.LeaseMark, int) ([]string, error) {
	return nil, nil
}

func lower(t *testing.T, k Kind, params string) (Lowered, *core.Refusal) {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(params), &p); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(p) // canonical, as the recipe freezer sends it
	return k.Lower(context.Background(), raw, "/src/app")
}

// An object store's need lowers to scratch, data, one port and the object,
// exports addr.api and id, and resolves every exact field it was asked.
func TestLowerObjectStore(t *testing.T) {
	k := Kind{Driver: &fake{}, Root: "/Users/edo/.lease", Platform: "linux/arm64", CPUs: 4, Memory: "4G"}
	low, err := lower(t, k, `{"image":"cgr.dev/chainguard/minio:latest","cmd":["server","/data"],"ports":{"api":9000},"data":"/data",
		"env":{"MINIO_ROOT_USER":"app","MINIO_ROOT_PASSWORD":"app-secret"},"ready":"http:api/minio/health/ready","memory":"1G"}`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, st := range low.Plan.Steps {
		names = append(names, st.StepName())
	}
	if !slices.Equal(names, []string{"scratch", "data", "api", Step}) {
		t.Fatalf("steps %v", names)
	}
	obj := low.Plan.Steps[3].(core.Object)
	if obj.Driver != "fake" || obj.ReadyWithin != core.DefaultReadyWithin {
		t.Fatalf("object %+v", obj)
	}
	var s Spec
	if err := json.Unmarshal(obj.Spec, &s); err != nil {
		t.Fatal(err)
	}
	want := Spec{
		Image: "cgr.dev/chainguard/minio@sha256:abc", Platform: "linux/arm64", Cmd: []string{"server", "/data"},
		Env:   []string{"MINIO_ROOT_PASSWORD=app-secret", "MINIO_ROOT_USER=app"},
		Ports: []Port{{Name: "api", Host: "${port.api}", Container: 9000}}, Data: &Mount{Host: "${dir.data}", Path: "/data"},
		CPUs: 4, MemoryMiB: 1024, Ready: "http:api/minio/health/ready",
	}
	if !reflect.DeepEqual(s, want) {
		t.Fatalf("spec\n%+v\nwant\n%+v", s, want)
	}
	if exp := low.Plan.Exports; len(exp) != 2 || exp[0] != (core.Export{Key: "addr.api", Value: "${out.addr.api}"}) || exp[1] != (core.Export{Key: "id", Value: "${out.id}"}) {
		t.Fatalf("exports %v", exp)
	}
	r := low.Plan.Resolved
	if r["image"] != "cgr.dev/chainguard/minio:latest" || r["digest"] != "sha256:abc" || r["platform"] != "linux/arm64" || r["cpus"] != "4" || r["memory"] != "1G" {
		t.Fatalf("resolved %v", r)
	}
	// I9: the core compares every asked exact field with Resolved.
	for f, v := range low.Asked {
		if r[f] != v {
			t.Fatalf("asked %s=%s, resolved %q: the core would refuse", f, v, r[f])
		}
	}
	if !strings.HasPrefix(low.Ident, "container {") {
		t.Fatalf("ident %q", low.Ident)
	}
}

// Asked sizes are kept as asked, and as the core reads them: a number and a
// string give the same exact field.
func TestLowerExactFields(t *testing.T) {
	k := Kind{Driver: &fake{}, Platform: "linux/amd64"}
	for _, params := range []string{
		`{"image":"redis:7","cpus":2,"memory":"512M","platform":"linux/amd64"}`,
		`{"image":"redis:7","cpus":"2","memory":"512M","platform":"linux/amd64"}`,
	} {
		low, err := lower(t, k, params)
		if err != nil {
			t.Fatal(err)
		}
		if low.Asked["cpus"] != "2" || low.Asked["memory"] != "512M" || low.Asked["image"] != "redis:7" || low.Asked["platform"] != "linux/amd64" {
			t.Fatalf("asked %v", low.Asked)
		}
		for f, v := range low.Asked {
			if low.Plan.Resolved[f] != v {
				t.Fatalf("%s: asked %s=%s, resolved %q", params, f, v, low.Plan.Resolved[f])
			}
		}
	}
	// Docker with no size asked and no default: unlimited, nothing resolved.
	low, err := lower(t, k, `{"image":"redis:7"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := low.Plan.Resolved["cpus"]; ok {
		t.Fatalf("resolved %v", low.Plan.Resolved)
	}
	var s Spec
	json.Unmarshal(low.Plan.Steps[len(low.Plan.Steps)-1].(core.Object).Spec, &s)
	if s.CPUs != 0 || s.MemoryMiB != 0 || s.Platform != "linux/amd64" {
		t.Fatalf("spec %+v", s)
	}
}

func TestLowerRefusals(t *testing.T) {
	k := Kind{Driver: &fake{}, Platform: "linux/arm64"}
	for params, want := range map[string]string{
		`{"image":"x","volume":"/v"}`:                           "takes no volume",
		`{"cmd":["x"]}`:                                         "exactly one of image and build",
		`{"image":"x","build":{"context":"."}}`:                 "exactly one of image and build",
		`{"image":"x","memory":"1.5G"}`:                         "memory",
		`{"image":"x","memory":"100K"}`:                         "whole number of MiB",
		`{"image":"x","memory":"512"}`:                          "memory",
		`{"image":"x","cpus":0}`:                                "cpus",
		`{"image":"x","cpus":1.5}`:                              "cpus",
		`{"image":"x","platform":"arm64"}`:                      "platform",
		`{"image":"x","ports":{"api":70000}}`:                   "port api",
		`{"image":"x","ports":{"API":80}}`:                      "port API",
		`{"image":"x","ports":{"api":80},"ready":"tcp:web"}`:    "names no port",
		`{"image":"x","ports":{"api":80},"ready":"grpc:api"}`:   "want tcp",
		`{"image":"x","data":"data"}`:                           "absolute path",
		`{"image":"x","env":{"A-B":"1"}}`:                       "env A-B",
		`{"image":"x","ready_within":3601}`:                     "ready_within",
		`{"build":{"context":"ctx","dockerfile":"Dockerfile"}}`: "build takes no dockerfile",
	} {
		_, err := lower(t, k, params)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", params, err, want)
		}
		if err != nil && (err.Class != core.ClassRefused || !strings.HasPrefix(err.Cause, "bad params: ")) {
			t.Errorf("%s: %+v, want refused: bad params", params, err)
		}
	}
}

func TestLowerBuild(t *testing.T) {
	k := Kind{Driver: &fake{}, Platform: "linux/arm64"}
	low, err := lower(t, k, `{"build":{"context":"docker/minio","file":"Containerfile"}}`)
	if err != nil {
		t.Fatal(err)
	}
	var s Spec
	json.Unmarshal(low.Plan.Steps[len(low.Plan.Steps)-1].(core.Object).Spec, &s)
	if s.Image != "" || *s.Build != (Build{Context: "/src/app/docker/minio", File: "/src/app/docker/minio/Containerfile"}) {
		t.Fatalf("spec %+v build %+v", s, s.Build)
	}
	if low.Plan.Resolved["build"] != "/src/app/docker/minio" {
		t.Fatalf("resolved %v", low.Plan.Resolved)
	}
}

func TestMiB(t *testing.T) {
	for in, want := range map[string]int64{"512M": 512, "512m": 512, "4G": 4096, "1T": 1 << 20, "2048K": 2} {
		if got, err := MiB(in); err != nil || got != want {
			t.Errorf("MiB(%s) = %d %v, want %d", in, got, err, want)
		}
	}
}

func TestNames(t *testing.T) {
	if k, step, ok := ParseName("lease-q8rt5-ctr"); !ok || k != "q8rt5" || step != "ctr" {
		t.Fatal(k, step, ok)
	}
	for _, bad := range []string{"lease-q8rt-ctr", "lease-q8rt5", "colima", "lease-q8rt5-"} {
		if _, _, ok := ParseName(bad); ok {
			t.Errorf("ParseName(%s) ok", bad)
		}
	}
	if m, ok := ParseMark("s3.minio-q8rt5/ctr"); !ok || m != (core.LeaseMark{ID: "s3.minio-q8rt5", Step: "ctr"}) {
		t.Fatal(m, ok)
	}
	for ref, want := range map[string]string{
		"docker.io/library/alpine:3.22": "docker.io/library/alpine", "localhost:5000/x:1@sha256:a": "localhost:5000/x",
		"localhost:5000/x": "localhost:5000/x", "redis": "redis",
	} {
		if Repo(ref) != want {
			t.Errorf("Repo(%s) = %s", ref, Repo(ref))
		}
	}
	// The label reread: the mark's value under the mark's key, nothing else.
	m := core.LeaseMark{ID: "s3-q8rt5", Step: "ctr"}
	for labels, want := range map[string]bool{
		`{"lease.mark":"s3-q8rt5/ctr"}`:       true,
		`{"lease.mark":"s3-q8rt5/other"}`:     false,
		`{"lease.mark":"s4-q8rt5/ctr"}`:       false,
		`{}`:                                  false,
		`{"other":"lease.mark=s3-q8rt5/ctr"}`: false,
	} {
		var l map[string]string
		json.Unmarshal([]byte(labels), &l)
		if (Object{Labels: l}).Carries(m) != want {
			t.Errorf("Carries over %s, want %v", labels, want)
		}
	}
}

func objects() []Object {
	lbl := func(v string) map[string]string { return map[string]string{LabelMark: v} }
	return []Object{
		{Name: "lease-aaaaa-ctr", Labels: lbl("s3-aaaaa/ctr"), Running: true, IP: netip.MustParseAddr("192.168.64.5"),
			Ports: []Published{{Host: netip.MustParseAddrPort("127.0.0.1:21412"), Container: 9000}}},
		{Name: "lease-bbbbb-ctr", Labels: lbl("s3-bbbbb/ctr"), Running: false},
		{Name: "lease-ccccc-ctr", Labels: lbl("other-zzzzz/ctr"), Running: true}, // the name's key and the label's lease differ
		{Name: "lease-ddddd-ctr", Labels: lbl("db-ddddd/other"), Running: true},  // the label's step is not the name's
		{Name: "lease-eeeee-ctr", Labels: map[string]string{}, Running: true},    // a look-alike: no label
		{Name: "colima-thing", Labels: lbl("x-fffff/ctr"), Running: true},        // a mark, but no lease name
		{Name: "lease-ggggg-ctr", Labels: lbl("s3-ggggg/ctr"), Running: true, IP: netip.MustParseAddr("192.168.64.9")},
	}
}

func TestLeftovers(t *testing.T) {
	k := Kind{Driver: &fake{objs: objects()}}
	in := world.Leftovers{Leases: map[core.Key][]string{"aaaaa": {"data"}}, Calls: []core.CallID{"1@2"}}
	out, err := k.Leftovers(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	want := map[core.Key][]string{"aaaaa": {"data", Step}, "ggggg": {Step}}
	if !reflect.DeepEqual(out.Leases, want) || !slices.Equal(out.Calls, in.Calls) {
		t.Fatalf("leftovers %v", out)
	}
	if !slices.Equal(in.Leases["aaaaa"], []string{"data"}) {
		t.Fatal("Leftovers changed its input")
	}
}

func TestOwner(t *testing.T) {
	k := Kind{Driver: &fake{objs: objects()}}
	for addr, want := range map[string]string{
		"127.0.0.1:21412":   "s3-aaaaa/ctr",
		"192.168.64.5:9000": "s3-aaaaa/ctr",
		"192.168.64.5:22":   "s3-aaaaa/ctr",
		"192.168.64.9:80":   "s3-ggggg/ctr",
		"127.0.0.1:21413":   "",
		"10.0.0.1:21412":    "",
	} {
		m, ok, err := k.Owner(context.Background(), netip.MustParseAddrPort(addr))
		got := ""
		if ok {
			got = string(m.ID) + "/" + m.Step
		}
		if err != nil || got != want {
			t.Errorf("Owner(%s) = %q %v, want %q", addr, got, err, want)
		}
	}
}

func TestDestroyLease(t *testing.T) {
	f := &fake{objs: objects()}
	k := Kind{Driver: f}
	if err := k.DestroyLease(context.Background(), "aaaaa", "s3-aaaaa"); err != nil {
		t.Fatal(err)
	}
	if err := k.DestroyLease(context.Background(), "ccccc", "other-ccccc"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.destroyed, []string{"lease-aaaaa-ctr"}) {
		t.Fatalf("destroyed %v", f.destroyed)
	}
}

// A forwarder whose connection to the container failed accepts, then closes
// at once: that is no answer. A server that keeps the connection open, or
// speaks first, answers.
func TestAnswers(t *testing.T) {
	serve := func(f func(net.Conn)) string {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { l.Close() })
		go func() {
			for {
				c, err := l.Accept()
				if err != nil {
					return
				}
				go f(c)
			}
		}()
		return l.Addr().String()
	}
	k := Kind{}
	ctx := context.Background()
	closes := serve(func(c net.Conn) { c.Close() })
	if err := k.answers(ctx, closes, ""); err == nil {
		t.Fatal("an at-once close answered")
	}
	waits := serve(func(c net.Conn) { buf := make([]byte, 1); c.Read(buf); c.Close() })
	if err := k.answers(ctx, waits, ""); err != nil {
		t.Fatalf("a server waiting for its client: %v", err)
	}
	speaks := serve(func(c net.Conn) { c.Write([]byte("+OK\r\n")); c.Close() })
	if err := k.answers(ctx, speaks, ""); err != nil {
		t.Fatalf("a server that speaks first: %v", err)
	}
	if err := k.answers(ctx, "127.0.0.1:1", ""); err == nil {
		t.Fatal("a refused connection answered")
	}
}
