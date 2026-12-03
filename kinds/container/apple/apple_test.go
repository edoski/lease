package apple

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/container/drivertest"
)

// The real-engine tests run only with LEASE_APPLE=1, on a Mac with Apple
// `container` installed and its kernel in place.
const image = "docker.io/library/busybox:1.37"

func engine(t *testing.T) {
	t.Helper()
	if os.Getenv("LEASE_APPLE") != "1" {
		t.Skip("LEASE_APPLE=1 runs the Apple container checks")
	}
}

// tracer records every invocation's arguments.
type tracer struct {
	mu   sync.Mutex
	runs [][]string
}

func (tr *tracer) add(args []string) {
	if os.Getenv("LEASE_TRACE") == "1" {
		println(time.Now().Format("15:04:05.000"), strings.Join(args, " "))
	}
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.runs = append(tr.runs, slices.Clone(args))
}

func (tr *tracer) all() [][]string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.runs)
}

func raw(args ...string) ([]byte, error) {
	if out, err := exec.Command("container", "system", "start", "--disable-kernel-install").CombinedOutput(); err != nil {
		return out, err
	}
	return exec.Command("container", args...).CombinedOutput()
}

func names() ([]string, error) {
	out, err := raw("ls", "--format", "json")
	if err != nil {
		return nil, err
	}
	objs, err := parse(out)
	var ns []string
	for _, o := range objs {
		ns = append(ns, o.Name)
	}
	return ns, err
}

func kind(d *Driver) container.Kind {
	return container.Kind{Driver: d, Platform: "linux/arm64", Fallback: true}
}

func footprint() (int64, error) {
	out, err := exec.Command("python3", "-I", "testdata/footprint.py").Output()
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return 0, errors.New("footprint: " + string(out))
	}
	return strconv.ParseInt(f[0], 10, 64)
}

func TestSuite(t *testing.T) {
	engine(t)
	tr := &tracer{}
	d := New(Config{Trace: tr.add})
	drivertest.Run(t, drivertest.Harness{
		Kind: kind(d), Image: image, Raw: raw, Names: names, Footprint: footprint,
		Log: t.Logf,
	})
	checkPlatform(t, tr)
}

// checkPlatform: every pull, run and build the driver ran carried
// --platform.
func checkPlatform(t *testing.T, tr *tracer) {
	t.Helper()
	counts := map[string]int{}
	for _, args := range tr.all() {
		verb := args[0]
		if verb == "image" && len(args) > 1 {
			verb = "image " + args[1]
		}
		switch verb {
		case "run", "build", "image pull":
			counts[verb]++
			if !slices.Contains(args, "--platform") {
				t.Errorf("%v runs without --platform", args)
			}
		}
	}
	t.Logf("--platform on every pull, run and build: %v", counts)
}

// TestSystemStop: the system stops after the last operation only when no
// container at all runs; a hand-made one keeps it up, and is left running.
func TestSystemStop(t *testing.T) {
	engine(t)
	d := New(Config{})
	k := kind(d)
	l := drivertest.Lower(t, k, map[string]any{"image": image, "cmd": []string{"sleep", "600"}})
	ctx := tctx(t)
	if _, err := k.StartObject(ctx, l.Key, l.Mark, l.Spec); err != nil {
		t.Fatal(err)
	}
	if st := sysStatus(t, d); st != "running" {
		t.Fatalf("with a lease's container running the system is %s", st)
	}

	hand := "l6-hand-" + string(core.NewKey(rand.IntN, nil))
	if out, err := raw("run", "-d", "--platform", "linux/arm64", "--name", hand, image, "sleep", "600"); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	defer raw("rm", "-f", hand)
	if err := k.DestroyObject(ctx, l.Key, l.Mark); err != nil {
		t.Fatal(err)
	}
	if st := sysStatus(t, d); st != "running" {
		t.Fatalf("the driver stopped the system while a hand-made container ran: %s", st)
	}
	if ns, _ := names(); !slices.Contains(ns, hand) {
		t.Fatal("the hand-made container stopped")
	}
	if out, err := raw("rm", "-f", hand); err != nil {
		t.Fatalf("%v %s", err, out)
	}

	// The next operation ends with nothing running: the system stops.
	if _, err := d.List(ctx, true); err != nil {
		t.Fatal(err)
	}
	if st := sysStatus(t, d); st == "running" {
		t.Fatal("the system still runs with no container")
	}
	t.Log("system stopped after the last operation with no container running; kept while a hand-made one ran")
}

// tctx bounds a test's engine calls, so a hung CLI fails the test.
func tctx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	return ctx
}

func sysStatus(t *testing.T, d *Driver) string {
	t.Helper()
	s, err := d.status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s.Status
}

// TestBuilderStop: a build runs the builder, which stops when the driver's
// last build ends; Destroy removes the built image and no pulled one.
func TestBuilderStop(t *testing.T) {
	engine(t)
	tr := &tracer{}
	d := New(Config{Trace: tr.add})
	k := kind(d)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte("FROM "+image+"\nRUN echo built > /built\nCMD [\"sleep\", \"600\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := drivertest.Lower(t, k, map[string]any{"build": map[string]any{"context": dir, "file": "Containerfile"}})
	ctx := tctx(t)
	t0 := time.Now()
	if _, err := k.StartObject(ctx, l.Key, l.Mark, l.Spec); err != nil {
		t.Fatal(err)
	}
	t.Logf("build and start: %.1fs", time.Since(t0).Seconds())
	defer k.DestroyObject(ctx, l.Key, l.Mark)
	if out, err := raw("exec", container.Name(l.Key, l.Mark.Step), "cat", "/built"); err != nil || strings.TrimSpace(string(out)) != "built" {
		t.Fatalf("built image: %q %v", out, err)
	}
	if ns, _ := names(); slices.ContainsFunc(ns, func(n string) bool { return strings.Contains(n, "buildkit") }) {
		t.Fatalf("the builder still runs after the last build: %v", ns)
	}
	stops := 0
	for _, a := range tr.all() {
		if len(a) >= 2 && a[0] == "builder" && a[1] == "stop" {
			stops++
		}
	}
	if stops != 1 {
		t.Fatalf("builder stop ran %d times", stops)
	}
	if err := k.DestroyObject(ctx, l.Key, l.Mark); err != nil {
		t.Fatal(err)
	}
	if _, err := raw("image", "inspect", container.Name(l.Key, l.Mark.Step)); err == nil {
		t.Fatal("Destroy left the built image")
	}
	if _, err := raw("image", "inspect", image); err != nil {
		t.Fatal("Destroy removed the pulled base image")
	}
	checkPlatform(t, tr)
}

// TestFallback: when the published loopback port does not answer, the
// object serves on its container address for its life, with a WARN. The
// loopback failure is forced through Dial; everything else is real.
func TestFallback(t *testing.T) {
	engine(t)
	d := New(Config{})
	k := kind(d)
	var dialer net.Dialer
	k.Dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.HasPrefix(addr, "127.0.0.1:") {
			return nil, errors.New("connect: no route to host")
		}
		return dialer.DialContext(ctx, network, addr)
	}
	l := drivertest.Lower(t, k, map[string]any{"image": image, "ports": map[string]any{"web": 8080}, "data": "/data",
		"cmd": []string{"httpd", "-f", "-p", "8080", "-h", "/data"}, "ready": "http:web/index.html"})
	ctx := tctx(t)
	up, err := k.StartObject(ctx, l.Key, l.Mark, l.Spec)
	if err != nil {
		t.Fatal(err)
	}
	defer k.DestroyObject(ctx, l.Key, l.Mark)
	o, _, _ := d.Observe(ctx, l.Key, l.Mark)
	if want := o.IP.String() + ":8080"; up.Out["addr.web"] != want {
		t.Fatalf("addr.web %s, want the container address %s", up.Out["addr.web"], want)
	}
	if want := string(l.Mark.ID) + " serves on its container address " + o.IP.String() + " (localhost publishing failed on this Mac)"; up.Warn != want {
		t.Fatalf("warn %q, want %q", up.Warn, want)
	}
	if got, err := drivertest.Get(up.Out["addr.web"]); err != nil || got != string(l.Mark.ID) {
		t.Fatalf("container address answers %q %v", got, err)
	}
	t.Logf("WARN=%s; addr.web=%s", up.Warn, up.Out["addr.web"])

	// Without the fallback the same failure fails the start, and stops what it made.
	k.Fallback = false
	if _, err := k.StartObject(ctx, l.Key, l.Mark, l.Spec); err == nil {
		t.Fatal("a failed loopback probe started without the fallback")
	}
	if o, ok, _ := d.Observe(ctx, l.Key, l.Mark); !ok || o.Running {
		t.Fatalf("a failed start left its object running: %v %v", ok, o.Running)
	}
}

// TestParse reads what 1.7.1 prints for a running container.
func TestParse(t *testing.T) {
	out := `[{"configuration":{"id":"lease-abcde-ctr","labels":{"lease.mark":"s3-abcde/ctr","lease.spec":"x"},
	"image":{"reference":"docker.io/library/alpine@sha256:1"},
	"publishedPorts":[{"containerPort":8080,"count":1,"hostAddress":"127.0.0.1","hostPort":24999,"proto":"tcp"}],
	"resources":{"cpuOverhead":1,"cpus":2,"memoryInBytes":268435456}},
	"status":{"networks":[{"ipv4Address":"192.168.64.2/24"}],"state":"running"}}]`
	objs, err := parse([]byte(out))
	if err != nil || len(objs) != 1 {
		t.Fatal(objs, err)
	}
	o := objs[0]
	m, ok := o.Mark()
	if !ok || m != (core.LeaseMark{ID: "s3-abcde", Step: "ctr"}) || !o.Running || o.CPUs != 2 || o.MemoryB != 256<<20 ||
		o.IP.String() != "192.168.64.2" || len(o.Ports) != 1 || o.Ports[0].Host.String() != "127.0.0.1:24999" || o.Ports[0].Container != 8080 {
		b, _ := json.Marshal(o)
		t.Fatalf("parsed %s", b)
	}
}

// TestNoEngine: with no CLI installed, a running-only list is empty, so the
// reconcile pass and I8 on a machine without containers start nothing.
func TestNoEngine(t *testing.T) {
	d := New(Config{Bin: filepath.Join(t.TempDir(), "container")})
	if objs, err := d.List(context.Background(), false); err != nil || objs != nil {
		t.Fatalf("List = %v, %v", objs, err)
	}
}
