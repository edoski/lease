// Package drivertest is the suite both container drivers pass on their real
// engine (unit L6): create idempotent by mark, a destroy that rereads the
// label and spares an unlabelled look-alike, List and Leftovers, Owner for
// I8, stop and restart keeping data, a lease's removal, and eight
// containers at once at their exact sizes. A driver's test builds a Harness
// and calls Run.
package drivertest

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/world"
)

// Harness is what a driver gives the suite.
type Harness struct {
	Kind container.Kind
	// Image has a busybox with httpd: docker.io/library/busybox:1.37.
	Image string
	// Raw runs the engine's own CLI: run, exec and rm, to make look-alikes
	// and look inside.
	Raw func(args ...string) ([]byte, error)
	// Names is the names of every running container, from the engine's CLI.
	Names func() ([]string, error)
	// Footprint is the engine's memory on the host in bytes; nil skips the
	// memory check (Docker's daemon keeps nothing per container to return).
	Footprint func() (int64, error)
	// Log receives the numbers the suite measured.
	Log func(format string, a ...any)
}

// Run runs the suite.
func Run(t *testing.T, h Harness) {
	s := &suite{h: h}
	for _, c := range []struct {
		name string
		f    func(*testing.T)
	}{
		{"CreateIdempotentByMark", s.createIdempotent},
		{"DestroySparesLookAlike", s.destroySparesLookAlike},
		{"ListAndLeftovers", s.listAndLeftovers},
		{"Owner", s.owner},
		{"StopKeepsData", s.stopKeepsData},
		{"DestroyLease", s.destroyLease},
		{"ExitFailsFast", s.exitFailsFast},
		{"EightAtOnce", s.eightAtOnce},
	} {
		t.Run(c.name, c.f)
	}
}

type suite struct{ h Harness }

// Lease is one container lease the suite made: its key, mark, folders,
// ports and lowered spec, expanded as the core would.
type Lease struct {
	Key   core.Key
	Mark  core.LeaseMark
	Data  string
	Ports map[string]uint16
	Spec  []byte // expanded
}

// FreePort is a loopback port nothing listens on now, and one no earlier
// call of this test binary returned: the kernel may hand a just-closed
// port out again, and EightAtOnce publishes eight at once (Linux CI at
// dbdbb4a: "Bind for 127.0.0.1:36257 failed: port is already allocated").
func FreePort(t *testing.T) uint16 {
	handed.Lock()
	defer handed.Unlock()
	for range 100 {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		p := uint16(l.Addr().(*net.TCPAddr).Port)
		l.Close()
		if !handed.ports[p] {
			handed.ports[p] = true
			return p
		}
	}
	t.Fatal("no loopback port this binary has not handed out")
	return 0
}

var handed = struct {
	sync.Mutex
	ports map[uint16]bool
}{ports: map[uint16]bool{}}

// Params is a web server on port 8080 serving its data folder.
func (s *suite) params(cpus int, mem string, extra string) map[string]any {
	p := map[string]any{
		"image": s.h.Image, "ports": map[string]any{"web": 8080}, "data": "/data",
		"cmd":   []string{"sh", "-c", extra + "exec httpd -f -p 8080 -h /data"},
		"ready": "http:web/index.html",
	}
	if cpus > 0 {
		p["cpus"] = cpus
	}
	if mem != "" {
		p["memory"] = mem
	}
	return p
}

// Lower lowers params for a new lease, with free ports and a data folder
// holding index.html, and expands its spec as the core would.
func Lower(t *testing.T, k container.Kind, params map[string]any) *Lease {
	t.Helper()
	key := core.NewKey(rand.IntN, nil)
	l := &Lease{Key: key, Mark: core.LeaseMark{ID: core.LeaseID("t-" + string(key)), Step: container.Step}, Ports: map[string]uint16{}}
	l.Data = t.TempDir()
	if err := os.WriteFile(filepath.Join(l.Data, "index.html"), []byte(string(l.Mark.ID)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l.Respec(t, k, params)
	return l
}

// Respec lowers params again for the same lease, keeping its ports and data.
func (l *Lease) Respec(t *testing.T, k container.Kind, params map[string]any) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	low, rf := k.Lower(ctx, params, kind.Machine{})
	if rf != nil {
		t.Fatalf("lower: %v", rf)
	}
	for _, st := range low.Plan.Steps {
		switch st := st.(type) {
		case core.Port:
			if l.Ports[st.Name] == 0 {
				l.Ports[st.Name] = FreePort(t)
			}
		case core.Object:
			l.Spec = st.Spec
		default:
		}
	}
	spec := string(l.Spec)
	for name, p := range l.Ports {
		spec = strings.ReplaceAll(spec, "${port."+name+"}", fmt.Sprint(p))
	}
	l.Spec = []byte(strings.ReplaceAll(spec, "${dir.data}", l.Data))
}

func (s *suite) lower(t *testing.T, cpus int, mem string) *Lease {
	t.Helper()
	l := Lower(t, s.h.Kind, s.params(cpus, mem, ""))
	t.Cleanup(func() { s.destroy(t, l) })
	return l
}

func (s *suite) start(t *testing.T, l *Lease) core.ObjectUp {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	up, f := s.h.Kind.StartObject(ctx, l.Key, l.Mark, l.Spec)
	if f != nil {
		t.Fatalf("start %s: %v", l.Mark.ID, f)
	}
	return up
}

func (s *suite) destroy(t *testing.T, l *Lease) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := s.h.Kind.DestroyObject(ctx, l.Key, l.Mark); err != nil {
		t.Errorf("destroy %s: %v", l.Mark.ID, err)
	}
}

func (s *suite) observe(t *testing.T, l *Lease) (container.Object, bool) {
	t.Helper()
	o, ok, err := s.h.Kind.Driver.Observe(context.Background(), l.Key, l.Mark)
	if err != nil {
		t.Fatal(err)
	}
	return o, ok
}

func (s *suite) list(t *testing.T) []container.Object {
	t.Helper()
	objs, err := s.h.Kind.Driver.List(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	return objs
}

// Get fetches http://addr/index.html.
func Get(addr string) (string, error) {
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + addr + "/index.html")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return strings.TrimSpace(string(b)), err
}

func (s *suite) serves(t *testing.T, l *Lease, up core.ObjectUp) {
	t.Helper()
	got, err := Get(up.Out["addr.web"])
	if err != nil || got != string(l.Mark.ID) {
		t.Fatalf("%s at %s answers %q, %v", l.Mark.ID, up.Out["addr.web"], got, err)
	}
}

// createIdempotent: a second start of the same mark and spec keeps the one
// object, running or stopped; a start with another spec replaces it.
func (s *suite) createIdempotent(t *testing.T) {
	l := s.lower(t, 1, "256M")
	up := s.start(t, l)
	s.serves(t, l, up)
	if up.H.Ref != container.Name(l.Key, container.Step) || up.Out["id"] != up.H.Ref {
		t.Fatalf("handle %+v, out %v", up.H, up.Out)
	}
	if want := "127.0.0.1:" + fmt.Sprint(l.Ports["web"]); up.Out["addr.web"] != want && up.Warn == "" {
		t.Fatalf("addr.web %s, want %s", up.Out["addr.web"], want)
	}
	s.exec(t, l, "touch /tmp/born")

	again := s.start(t, l) // a retried start: the same object keeps running
	s.serves(t, l, again)
	if !s.has(t, l, "/tmp/born") {
		t.Fatal("a second create of the same spec replaced the running object")
	}
	if n := s.count(t, l); n != 1 {
		t.Fatalf("%d objects carry the mark after two creates", n)
	}

	if err := s.h.Kind.StopObject(context.Background(), l.Key, l.Mark); err != nil {
		t.Fatal(err)
	}
	s.start(t, l) // a stopped object of the same spec starts again, rootfs kept
	if !s.has(t, l, "/tmp/born") {
		t.Fatal("a create over a stopped object of the same spec replaced it")
	}

	l.Respec(t, s.h.Kind, s.params(2, "256M", ""))
	s.serves(t, l, s.start(t, l))
	if s.has(t, l, "/tmp/born") {
		t.Fatal("a create with another spec kept the old object")
	}
	if o, _ := s.observe(t, l); o.CPUs != 2 {
		t.Fatalf("replaced object has %d CPUs, want 2", o.CPUs)
	}
	if n := s.count(t, l); n != 1 {
		t.Fatalf("%d objects carry the mark after a replace", n)
	}
}

func (s *suite) exec(t *testing.T, l *Lease, sh string) {
	t.Helper()
	if out, err := s.h.Raw("exec", container.Name(l.Key, l.Mark.Step), "sh", "-c", sh); err != nil {
		t.Fatalf("exec %s: %v %s", sh, err, out)
	}
}

func (s *suite) has(t *testing.T, l *Lease, path string) bool {
	t.Helper()
	_, err := s.h.Raw("exec", container.Name(l.Key, l.Mark.Step), "test", "-e", path)
	return err == nil
}

func (s *suite) count(t *testing.T, l *Lease) int {
	t.Helper()
	n := 0
	for _, o := range s.list(t) {
		if m, ok := o.Mark(); ok && m == l.Mark {
			n++
		}
	}
	return n
}

// lookAlike runs an object named for (key, step) that the core never made:
// no label, or another lease's mark.
func (s *suite) lookAlike(t *testing.T, k core.Key, labels ...string) string {
	t.Helper()
	name := container.Name(k, container.Step)
	args := []string{"run", "-d", "--platform", s.h.Kind.Platform, "--name", name}
	for _, l := range labels {
		args = append(args, "--label", l)
	}
	if out, err := s.h.Raw(append(args, s.h.Image, "sleep", "600")...); err != nil {
		t.Fatalf("look-alike: %v %s", err, out)
	}
	t.Cleanup(func() { s.h.Raw("rm", "-f", name) })
	return name
}

func (s *suite) running(t *testing.T, name string) bool {
	t.Helper()
	names, err := s.h.Names()
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(names, name)
}

// destroySparesLookAlike: an object of the lease's name without its mark,
// or with another lease's, survives Stop, Destroy, DestroyLease and a
// Create, which refuses it; so does an image tagged with the lease's name
// that no build of the lease made.
func (s *suite) destroySparesLookAlike(t *testing.T) {
	l := s.lower(t, 0, "")
	tag := container.Name(l.Key, container.Step)
	if out, err := s.h.Raw("image", "tag", s.h.Image, tag); err != nil {
		t.Fatalf("tag: %v %s", err, out)
	}
	t.Cleanup(func() { s.h.Raw("image", "rm", tag) })
	if err := s.h.Kind.DestroyObject(context.Background(), l.Key, l.Mark); err != nil {
		t.Fatal(err)
	}
	if _, err := s.h.Raw("image", "inspect", tag); err != nil {
		t.Fatalf("Destroy removed the image %s, which no build of the lease made", tag)
	}

	for _, labels := range [][]string{nil, {container.LabelMark + "=t-other/" + container.Step}} {
		l := s.lower(t, 0, "")
		name := s.lookAlike(t, l.Key, labels...)
		ctx := context.Background()
		if _, f := s.h.Kind.StartObject(ctx, l.Key, l.Mark, l.Spec); f == nil {
			t.Fatalf("labels %v: a create over a look-alike succeeded", labels)
		}
		if err := s.h.Kind.StopObject(ctx, l.Key, l.Mark); err != nil {
			t.Fatal(err)
		}
		if err := s.h.Kind.DestroyObject(ctx, l.Key, l.Mark); err != nil {
			t.Fatal(err)
		}
		if err := s.h.Kind.DestroyLease(ctx, l.Key, l.Mark.ID); err != nil {
			t.Fatal(err)
		}
		if !s.running(t, name) {
			t.Fatalf("labels %v: the look-alike %s was stopped or destroyed", labels, name)
		}
		if _, ok := s.observe(t, l); ok {
			t.Fatalf("labels %v: Observe claims the look-alike", labels)
		}
	}
}

// listAndLeftovers: List shows labelled objects, running and stopped, and no
// look-alike; Leftovers adds each running one's key and step to the scan,
// and nothing for a stopped one.
func (s *suite) listAndLeftovers(t *testing.T) {
	a, b := s.lower(t, 0, ""), s.lower(t, 0, "")
	s.start(t, a)
	s.start(t, b)
	if err := s.h.Kind.StopObject(context.Background(), b.Key, b.Mark); err != nil {
		t.Fatal(err)
	}
	stray := core.NewKey(rand.IntN, nil)
	s.lookAlike(t, stray)

	seen := map[core.LeaseMark]bool{}
	for _, o := range s.list(t) {
		if k, _, _ := container.ParseName(o.Name); k == stray {
			t.Fatalf("List shows the unlabelled look-alike %s", o.Name)
		}
		if m, ok := o.Mark(); ok {
			seen[m] = o.Running
		}
	}
	if run, ok := seen[a.Mark]; !ok || !run {
		t.Fatalf("List: %s running=%v listed=%v", a.Mark.ID, run, ok)
	}
	if run, ok := seen[b.Mark]; !ok || run {
		t.Fatalf("List: stopped %s running=%v listed=%v", b.Mark.ID, run, ok)
	}

	in := world.Leftovers{Leases: map[core.Key][]string{"zzzzz": {"data"}}}
	out, err := s.h.Kind.Leftovers(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(out.Leases[a.Key], []string{container.Step}) {
		t.Fatalf("Leftovers for the running %s: %v", a.Key, out.Leases[a.Key])
	}
	if _, ok := out.Leases[b.Key]; ok {
		t.Fatalf("Leftovers lists the stopped %s", b.Key)
	}
	if _, ok := out.Leases[stray]; ok {
		t.Fatal("Leftovers lists the look-alike")
	}
	if !slices.Equal(out.Leases["zzzzz"], []string{"data"}) {
		t.Fatalf("Leftovers dropped the folders it was given: %v", out.Leases)
	}
}

// owner: the published loopback port and the container's own address name
// the object's mark; a port nobody publishes names nothing (I8).
func (s *suite) owner(t *testing.T) {
	l := s.lower(t, 0, "")
	s.start(t, l)
	ctx := context.Background()
	lo := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), l.Ports["web"])
	if m, ok, err := s.h.Kind.Owner(ctx, lo); err != nil || !ok || m != l.Mark {
		t.Fatalf("Owner(%s) = %v %v %v", lo, m, ok, err)
	}
	o, _ := s.observe(t, l)
	own := netip.AddrPortFrom(o.IP, 8080)
	if m, ok, err := s.h.Kind.Owner(ctx, own); err != nil || !ok || m != l.Mark {
		t.Fatalf("Owner(%s) = %v %v %v", own, m, ok, err)
	}
	free := netip.AddrPortFrom(netip.MustParseAddr("127.0.0.1"), FreePort(t))
	if _, ok, err := s.h.Kind.Owner(ctx, free); err != nil || ok {
		t.Fatalf("Owner(%s) claims a free port: %v %v", free, ok, err)
	}
	start := time.Now()
	const n = 20
	for range n {
		s.h.Kind.Owner(ctx, lo)
	}
	s.logf("Owner: %.1f ms per call over %d calls", float64(time.Since(start).Microseconds())/1000/n, n)
}

// stopKeepsData: a stop keeps the object and its data folder; the next
// start serves what was written before.
func (s *suite) stopKeepsData(t *testing.T) {
	l := s.lower(t, 0, "")
	up := s.start(t, l)
	s.exec(t, l, "echo kept > /data/kept.txt")
	if err := s.h.Kind.StopObject(context.Background(), l.Key, l.Mark); err != nil {
		t.Fatal(err)
	}
	if o, ok := s.observe(t, l); !ok || o.Running {
		t.Fatalf("after Stop: exists %v running %v", ok, o.Running)
	}
	if _, err := Get(up.Out["addr.web"]); err == nil {
		t.Fatal("a stopped object still answers")
	}
	up = s.start(t, l)
	c := http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + up.Out["addr.web"] + "/kept.txt")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.TrimSpace(string(b)) != "kept" {
		t.Fatalf("after restart: %q", b)
	}
	s.destroy(t, l)
	if _, ok := s.observe(t, l); ok {
		t.Fatal("Destroy left the object")
	}
	if _, err := os.Stat(filepath.Join(l.Data, "kept.txt")); err != nil {
		t.Fatalf("Destroy touched the data folder, which the core removes: %v", err)
	}
	s.destroy(t, l) // missing is no error
}

// destroyLease: every object of the lease goes, another lease's stays.
func (s *suite) destroyLease(t *testing.T) {
	a, b := s.lower(t, 0, ""), s.lower(t, 0, "")
	s.start(t, a)
	s.start(t, b)
	if err := s.h.Kind.DestroyLease(context.Background(), a.Key, a.Mark.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.observe(t, a); ok {
		t.Fatal("DestroyLease left the lease's object")
	}
	if o, ok := s.observe(t, b); !ok || !o.Running {
		t.Fatal("DestroyLease touched another lease's object")
	}
}

// exitFailsFast: a container that exits before it answers fails its start
// in seconds, not at its bound, with its last log lines.
func (s *suite) exitFailsFast(t *testing.T) {
	p := s.params(0, "", "")
	p["cmd"] = []string{"sh", "-c", "echo boom-$((6*7)); sleep 2; exit 3"}
	l := Lower(t, s.h.Kind, p)
	t.Cleanup(func() { s.destroy(t, l) })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	t0 := time.Now()
	_, e := s.h.Kind.StartObject(ctx, l.Key, l.Mark, l.Spec)
	if e == nil || e.Cause.Kind != "exit" || !slices.Contains(e.Tail, "boom-42") {
		t.Fatalf("start of an exiting container: %+v", e)
	}
	if took := time.Since(t0); took > 15*time.Second {
		t.Fatalf("an exiting container failed its start after %s", took)
	}
	s.logf("an exiting container failed its start in %.1fs: %s; tail %q", time.Since(t0).Seconds(), e.Cause.Line, e.Tail)
}

// eightAtOnce: eight containers start in parallel, each at its own exact
// size, each touching 60 MiB; every one serves; at removal the engine's
// memory goes back to what it was before (the riskiest assumption of L6).
func (s *suite) eightAtOnce(t *testing.T) {
	const n = 8
	const touchMiB = 60 // the guest's /dev/shm is a 64 MiB tmpfs, and it may not mount another
	touch := fmt.Sprintf("dd if=/dev/zero of=/dev/shm/fill bs=1M count=%d 2>/dev/null && ", touchMiB)
	leases := make([]*Lease, n)
	spread := min(4, runtime.NumCPU()) // Docker refuses more CPUs than the host has
	for i := range leases {
		cpus, mem := 1+i%spread, fmt.Sprintf("%dM", 256+64*i)
		leases[i] = Lower(t, s.h.Kind, s.params(cpus, mem, touch))
	}
	defer func() {
		if os.Getenv("LEASE_KEEP") == "1" {
			return
		}
		for _, l := range leases {
			s.destroy(t, l)
		}
	}()
	before := s.footprint(t)

	ups := make([]core.ObjectUp, n)
	took := make([]time.Duration, n)
	errs := make([]*kind.Failed, n)
	var wg sync.WaitGroup
	t0 := time.Now()
	for i, l := range leases {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			s0 := time.Now()
			ups[i], errs[i] = s.h.Kind.StartObject(ctx, l.Key, l.Mark, l.Spec)
			took[i] = time.Since(s0)
		})
	}
	wg.Wait()
	wall := time.Since(t0)
	for i, err := range errs {
		if err != nil {
			t.Fatalf("container %d: %v", i, err)
		}
	}
	for i, l := range leases {
		s.serves(t, l, ups[i])
		o, _ := s.observe(t, l)
		cpus, mem := 1+i%spread, int64(256+64*i)<<20
		if o.CPUs != cpus || o.MemoryB != mem {
			t.Fatalf("container %d recorded %d CPUs and %d bytes, asked %d and %d", i, o.CPUs, o.MemoryB, cpus, mem)
		}
		out, _ := s.h.Raw("exec", container.Name(l.Key, l.Mark.Step), "sh", "-c", "echo nproc=$(nproc) mem_total_mib=$(free -m | awk '/Mem/{print $2}') shm_mib=$(du -m /dev/shm/fill | cut -f1) cgroup_mem=$(cat /sys/fs/cgroup/memory.max 2>/dev/null) cgroup_cpu=$(cat /sys/fs/cgroup/cpu.max 2>/dev/null | tr ' ' /)")
		s.logf("container %d: asked %d CPUs %d MiB; guest: %s; start %.2fs; warn %q", i, cpus, mem>>20, strings.Join(strings.Fields(string(out)), " "), took[i].Seconds(), ups[i].Warn)
	}
	during := s.footprint(t)
	slices.Sort(took)
	s.logf("eight at once: wall %.2fs, start p50 %.2fs, max %.2fs", wall.Seconds(), took[n/2].Seconds(), took[n-1].Seconds())

	t1 := time.Now()
	for _, l := range leases {
		s.destroy(t, l)
	}
	removed := time.Since(t1)
	after := s.footprint(t)
	if s.h.Footprint == nil {
		return
	}
	s.logf("engine footprint: before %d MiB, eight running %d MiB, after removal (%.1fs) %d MiB", before>>20, during>>20, removed.Seconds(), after>>20)
	if during-before < n*touchMiB<<20 {
		t.Fatalf("eight containers touching %d MiB each raised the footprint by only %d MiB", touchMiB, (during-before)>>20)
	}
	if after-before > 64<<20 {
		t.Fatalf("footprint after removal %d MiB, before %d MiB: memory not returned", after>>20, before>>20)
	}
}

func (s *suite) footprint(t *testing.T) int64 {
	t.Helper()
	if s.h.Footprint == nil {
		return 0
	}
	b, err := s.h.Footprint()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (s *suite) logf(format string, a ...any) {
	if s.h.Log != nil {
		s.h.Log(format, a...)
	}
}
