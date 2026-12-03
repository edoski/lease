//go:build darwin || linux

// Command l5check runs unit L5's check (docs/design.md §14, docs/postgres.md)
// on this machine's packaged PostgreSQL, through the real reducer, executor,
// platform, pg kind and the daemon's machine. It touches only clusters it
// starts, under -root.
//
//  1. The riskiest assumption: two leases started at once beside a stray
//     cluster, all three SIGKILLed, one deleted: ipcs shows exactly that
//     lease's ids gone (on the Mac its segment and its sets at inode+1 to
//     inode+7), the others' kept.
//
//  2. `lease get pg major=17 extensions=vector` ready, vector loadable.
//
//  3. major=16 refused as unsatisfiable.
//
//  4. A SIGKILL then a delete leaves none of the cluster's ids.
//
//  5. One template build per key; waiters served from it.
//
//  6. The store keeps the newest three templates per family; a lease of an
//     evicted template still serves.
//
//  7. Template clones timed at sizes below 321 MB.
//
//     go run ./scripts/l5check            # the Mac
//     systemd-run --user --pipe --wait … go run ./scripts/l5check   # Linux, as a user service
//
// It removes every lease, cluster and template it made, and exits 1 on any
// failure.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
	"github.com/edoski/lease/kinds/pg"
)

var failed bool

func pass(name, format string, a ...any) {
	fmt.Printf("PASS %s: %s\n", name, fmt.Sprintf(format, a...))
}

func fail(name, format string, a ...any) {
	failed = true
	fmt.Printf("FAIL %s: %s\n", name, fmt.Sprintf(format, a...))
}

func main() {
	shim()
	home, _ := os.UserHomeDir()
	root := flag.String("root", filepath.Join(home, ".lx", "l5"), "lease root for the check; short, for socket paths")
	only := flag.String("only", "", "run only the checks whose names contain this")
	sizes := flag.String("sizes", "0,50000,100000,140000", "rows in each timed template (about 1.8 KB each with their WAL)")
	flag.Parse()

	tcs := map[string]pg.Toolchain{}
	for major, bin := range bins() {
		tc, err := pg.Probe(major, core.AbsPath(bin))
		if err != nil {
			fmt.Fprintln(os.Stderr, "l5check:", err)
			continue
		}
		tcs[major] = tc
		fmt.Printf("toolchain %s: %s at %s, vector %q\n", major, tc.Version, bin, tc.Ext["vector"])
	}
	if _, ok := tcs["17"].Ext["vector"]; !ok {
		fmt.Fprintln(os.Stderr, "l5check: needs PostgreSQL 17 with pgvector from the machine's packages")
		os.Exit(2)
	}
	config := map[string]pg.Toolchain{} // machine config's [pg.bin]: 17 and 18, as `lease setup` writes them
	for _, m := range []string{"17", "18"} {
		if tc, ok := tcs[m]; ok {
			config[m] = tc
		}
	}
	h, err := newHarness(core.AbsPath(*root), config, newPlatform)
	if err != nil {
		fmt.Fprintln(os.Stderr, "l5check:", err)
		os.Exit(2)
	}
	co := filepath.Join(*root, "checkout")
	os.MkdirAll(co, 0o700)
	m := requester{Machine: kind.Machine{
		Root: core.AbsPath(*root), SocketLimit: h.p.Layout().SocketLimit, PATH: os.Getenv("PATH"),
		Checkout: core.AbsPath(co),
		Look:     func(n string) (core.AbsPath, error) { p, err := exec.LookPath(n); return core.AbsPath(p), err },
		Inputs:   func([]string) (core.Hash, error) { return "", nil },
	}, Toolchains: config}
	c := &checks{h: h, m: m, tcs: tcs, root: *root, base: snapshot()}
	defer c.cleanup()
	run := func(name string, f func(string)) {
		if *only == "" || strings.Contains(name, *only) {
			f(name)
		}
	}
	run("riskiest", c.riskiest)
	run("vector", c.vector)
	run("unsatisfiable", c.unsatisfiable)
	run("kill-delete", c.killDelete)
	run("one-build", c.oneBuild)
	run("gc", c.gc)
	run("clones", func(n string) { c.clones(n, *sizes) })
	c.cleanup()
	c.leaks()
	if len(h.leases()) == 0 && c.stray == "" {
		os.RemoveAll(*root)
	}
	if failed {
		os.Exit(1)
	}
}

type checks struct {
	h     *harness
	m     requester
	tcs   map[string]pg.Toolchain
	root  string
	base  map[ipcID]bool
	made  []core.LeaseID
	ids   []core.SysVID // every id a cluster of the check recorded
	stray string
	tag   int
}

// unique makes a request's template content new, so its key is fresh.
func (c *checks) unique(what string) string {
	c.tag++
	return fmt.Sprintf("l5check %s %d %d", what, os.Getpid(), c.tag)
}

func (c *checks) get(name string, params map[string]any) (core.Reply, error) {
	r, err := c.h.get(name, params, c.m)
	if err == nil && r.Refusal != nil {
		err = r.Refusal
	}
	if r.Lease != "" {
		c.made = append(c.made, r.Lease)
		if up, ok := c.h.run(r.Lease, pg.StepPostgres).(core.ProcUp); ok {
			c.ids = append(c.ids, up.SysV...)
		}
	}
	return r, err
}

func (c *checks) rm(id core.LeaseID) error {
	c.made = slices.DeleteFunc(c.made, func(x core.LeaseID) bool { return x == id })
	return c.h.rm(id)
}

func (c *checks) cleanup() {
	for _, id := range c.h.leases() {
		if err := c.rm(id); err != nil {
			fmt.Fprintln(os.Stderr, "l5check: cleanup:", err)
		}
	}
	if c.stray != "" {
		c.killStray()
	}
	os.RemoveAll(filepath.Join(c.root, "tpl"))
}

// leaks: every id a cluster of the check recorded is gone.
func (c *checks) leaks() {
	now := snapshot()
	var left []string
	for _, id := range c.ids {
		if now[ipcID{id.Kind, id.ID}] {
			left = append(left, fmt.Sprintf("%c %d", id.Kind, id.ID))
		}
	}
	if len(left) > 0 {
		fail("no-leaks", "%d ids the check's clusters made are still there: %v", len(left), left)
		return
	}
	pass("no-leaks", "all %d ids the check's clusters made are gone; %d ids of other clusters on the machine untouched", len(c.ids), len(c.base))
}

func idSet(ids []core.SysVID) map[ipcID]bool {
	out := map[ipcID]bool{}
	for _, id := range ids {
		out[ipcID{id.Kind, id.ID}] = true
	}
	return out
}

func describe(ids []core.SysVID) string {
	var m, s []string
	for _, id := range ids {
		if id.Kind == 'm' {
			m = append(m, fmt.Sprintf("m %d key %#x", id.ID, id.Key))
		} else {
			s = append(s, fmt.Sprintf("%#x", id.Key))
		}
	}
	out := strings.Join(m, ", ")
	if len(s) > 0 {
		out += fmt.Sprintf(" + %d sets keyed %s..%s", len(s), s[0], s[len(s)-1])
	}
	return out
}

func (c *checks) sysv(id core.LeaseID) (int, []core.SysVID) {
	switch run := c.h.run(id, pg.StepPostgres).(type) {
	case core.ProcUp:
		return run.H.Pid, run.SysV
	case core.ProcDown:
		return run.Last.Pid, run.SysV
	default:
		return 0, nil
	}
}

func inode(path string) int64 {
	var st syscall.Stat_t
	syscall.Stat(path, &st)
	return int64(st.Ino)
}

// killPostmaster SIGKILLs a lease's postmaster and waits until no process of
// the lease is left.
func (c *checks) killPostmaster(id core.LeaseID) error {
	pid, _ := c.sysv(id)
	l := c.h.lease(id)
	if pid == 0 || l == nil {
		return fmt.Errorf("%s has no postmaster", id)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		return err
	}
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ms, _ := c.h.p.Members(l.Key); len(ms) == 0 {
			return nil
		}
	}
	return fmt.Errorf("%s: processes left 10s after the SIGKILL", id)
}

// ---------- 1. the riskiest assumption ----------

func (c *checks) riskiest(name string) {
	before := snapshot()
	if err := c.startStray(); err != nil {
		fail(name, "stray cluster: %v", err)
		return
	}
	strayIDs := diff(snapshot(), before)
	params := map[string]any{"major": "17", "comment": c.unique("riskiest")}
	var wg sync.WaitGroup
	reps := make([]core.Reply, 2)
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); reps[i], errs[i] = c.h.get(fmt.Sprintf("risk%d", i), params, c.m) }()
	}
	wg.Wait()
	for i, r := range reps {
		if r.Lease != "" {
			c.made = append(c.made, r.Lease)
		}
		if errs[i] != nil || r.Refusal != nil {
			fail(name, "lease %d: %v %v", i, errs[i], r.Refusal)
			return
		}
	}
	a, b := reps[0].Lease, reps[1].Lease
	pa, ia := c.sysv(a)
	pb, ib := c.sysv(b)
	c.ids = append(c.ids, ia...)
	c.ids = append(c.ids, ib...)
	la, lb := c.h.lease(a), c.h.lease(b)
	for _, x := range []struct {
		id  core.LeaseID
		l   *core.Lease
		ids []core.SysVID
	}{{a, la, ia}, {b, lb, ib}} {
		ino := inode(filepath.Join(c.root, string(x.l.Key), "data", pg.ClusterDir))
		fmt.Printf("  %s: data/pg inode %d (%#x); recorded %s\n", x.id, ino, ino, describe(x.ids))
	}
	fmt.Printf("  stray: %d ids (%s)\n", len(strayIDs), strings.Join(strayIDs, ", "))
	if err := c.killPostmaster(a); err != nil {
		fail(name, "%v", err)
	}
	if err := c.killPostmaster(b); err != nil {
		fail(name, "%v", err)
	}
	strayPid := c.strayPid()
	syscall.Kill(strayPid, syscall.SIGKILL)
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && syscall.Kill(strayPid, 0) == nil; time.Sleep(10 * time.Millisecond) {
	}
	time.Sleep(200 * time.Millisecond) // the stray's backends exit after it (0.06 s, P2)
	killed := snapshot()
	for _, set := range [][]core.SysVID{ia, ib} {
		for id := range idSet(set) {
			if !killed[id] {
				fail(name, "id %v gone before any delete: the SIGKILL did not leave it", id)
			}
		}
	}
	t0 := time.Now()
	if err := c.rm(a); err != nil {
		fail(name, "rm: %v", err)
		return
	}
	took := time.Since(t0)
	after := snapshot()
	gone := map[ipcID]bool{}
	for id := range killed {
		if !after[id] {
			gone[id] = true
		}
	}
	want := idSet(ia)
	var lost []string
	for id := range gone {
		if !want[id] {
			lost = append(lost, fmt.Sprintf("%c %d", id.kind, id.id))
		}
	}
	var kept []string
	for id := range want {
		if after[id] {
			kept = append(kept, fmt.Sprintf("%c %d", id.kind, id.id))
		}
	}
	others := len(idSet(ib)) + len(strayIDs)
	for id := range idSet(ib) {
		if !after[id] {
			lost = append(lost, fmt.Sprintf("%c %d (other lease)", id.kind, id.id))
		}
	}
	switch {
	case len(lost) > 0:
		fail(name, "the delete of %s removed ids it did not record: %v", a, lost)
	case len(kept) > 0:
		fail(name, "the delete of %s left its ids %v", a, kept)
	case len(ia) != wantIDs:
		fail(name, "%s recorded %d ids, want %d", a, len(ia), wantIDs)
	default:
		pass(name, "after SIGKILL of %s, %s and a stray (pids %d, %d, %d), rm %s (%s) removed exactly its %d ids; the other lease's %d and the stray's %d stayed",
			a, b, pa, pb, strayPid, a, took.Round(time.Millisecond), len(gone), len(ib), others-len(ib))
	}
	if err := c.rm(b); err != nil {
		fail(name, "rm %s: %v", b, err)
	}
	c.killStray()
}

func (c *checks) strayDir() string { return filepath.Join(c.root, "stray") }

func (c *checks) startStray() error {
	bin := string(c.tcs["17"].Bin)
	dir := c.strayDir()
	os.RemoveAll(dir)
	sock := filepath.Join(c.root, "ss")
	os.MkdirAll(sock, 0o700)
	if out, err := exec.Command(bin+"/initdb", "-D", dir, "-U", "postgres", "--auth=trust", "-E", "UTF8", "--locale=C").CombinedOutput(); err != nil {
		return fmt.Errorf("initdb: %v: %s", err, out)
	}
	c.stray = dir
	out, err := exec.Command(bin+"/pg_ctl", "-D", dir, "-l", dir+".log", "-w", "-o", "-p 32700 -k "+sock+" -c listen_addresses=", "start").CombinedOutput()
	if err != nil {
		return fmt.Errorf("pg_ctl start: %v: %s", err, out)
	}
	return nil
}

func (c *checks) strayPid() int {
	b, _ := os.ReadFile(filepath.Join(c.strayDir(), "postmaster.pid"))
	pid, _ := strconv.Atoi(strings.SplitN(string(b), "\n", 2)[0])
	return pid
}

// killStray removes the stray: stopped fast if it runs, else what its
// killed postmaster left reclaimed the way a stale template stage is.
func (c *checks) killStray() {
	if pid := c.strayPid(); pid > 0 && syscall.Kill(pid, 0) == nil {
		exec.Command(string(c.tcs["17"].Bin)+"/pg_ctl", "-D", c.strayDir(), "-m", "fast", "-w", "stop").Run()
	}
	if ok, err := pg.ReclaimCluster(core.AbsPath(c.strayDir())); !ok || err != nil {
		fmt.Fprintf(os.Stderr, "l5check: stray not reclaimed: %v\n", err)
		return
	}
	os.RemoveAll(c.strayDir())
	os.Remove(c.strayDir() + ".log")
	c.stray = ""
}

// ---------- 2 to 4 ----------

func (c *checks) vector(name string) {
	r, err := c.get("vec", map[string]any{"major": "17", "extensions": "vector"})
	if err != nil {
		fail(name, "%v", err)
		return
	}
	ex := exports(r)
	for _, k := range []string{"LEASE", "url.postgres", "port", "sock"} {
		fmt.Printf("  %s=%s\n", k, ex[k])
	}
	out, err := exec.Command(string(c.tcs["17"].Bin)+"/psql", ex["url.postgres"], "-XAtc",
		"select extversion from pg_extension where extname = 'vector'; select '[1,2,3]'::vector <-> '[1,2,4]'::vector; show max_connections").CombinedOutput()
	got := strings.Fields(string(out))
	if err != nil || len(got) != 3 || got[0] != c.tcs["17"].Ext["vector"] || got[1] != "1" || got[2] != "100" {
		fail(name, "psql: %v %q", err, out)
		return
	}
	g := c.h.got(r.Lease)
	pass(name, "%s ready in %s (template %s, clone %s by %s); vector %s answers, max_connections 100", r.Lease,
		c.h.readyAt[r.Lease].Round(time.Millisecond), map[bool]string{true: "built", false: "stored"}[g.Built], g.Clone.Round(time.Millisecond), g.Mode, got[0])
}

func (c *checks) unsatisfiable(name string) {
	_, u := lower(map[string]any{"major": "16"}, c.m)
	if u == nil || u.Class != core.ClassUnsatisfiable {
		fail(name, "major=16 with [pg.bin] 17 and 18: %v", u)
		return
	}
	fmt.Printf("  lease: %s\n", u.Error())
	all := c.m
	all.Toolchains = c.tcs
	if _, ok := c.tcs["16"]; ok {
		_, u2 := lower(map[string]any{"major": "16", "extensions": "vector"}, all)
		if u2 == nil || u2.Class != core.ClassUnsatisfiable {
			fail(name, "major=16 extensions=vector with 16 configured: %v", u2)
			return
		}
		fmt.Printf("  lease: %s\n", u2.Error())
	}
	pass(name, "major=16 refused before anything starts")
}

func (c *checks) killDelete(name string) {
	r, err := c.get("kd", map[string]any{"major": "17", "extensions": "vector"})
	if err != nil {
		fail(name, "%v", err)
		return
	}
	_, ids := c.sysv(r.Lease)
	c.ids = append(c.ids, ids...)
	ready := snapshot()
	present := 0
	for id := range idSet(ids) {
		if ready[id] {
			present++
		}
	}
	if err := c.killPostmaster(r.Lease); err != nil {
		fail(name, "%v", err)
		return
	}
	killed := snapshot()
	leaked := 0
	for id := range idSet(ids) {
		if killed[id] {
			leaked++
		}
	}
	if err := c.rm(r.Lease); err != nil {
		fail(name, "%v", err)
		return
	}
	after := snapshot()
	left := 0
	for id := range idSet(ids) {
		if after[id] {
			left++
		}
	}
	if present != wantIDs || leaked != wantIDs || left != 0 {
		fail(name, "ids at ready %d (want %d), after SIGKILL %d, after delete %d (want 0)", present, wantIDs, leaked, left)
		return
	}
	pass(name, "%d ids at ready (%s), %d still there after SIGKILL, 0 after the delete", present, describe(ids), leaked)
}

// ---------- 5 and 6: the template store ----------

func (c *checks) oneBuild(name string) {
	params := map[string]any{"major": "17", "extensions": "vector", "comment": c.unique("one-build")}
	const n = 4
	var wg sync.WaitGroup
	reps := make([]core.Reply, n)
	errs := make([]error, n)
	for i := range n {
		wg.Add(1)
		go func() { defer wg.Done(); reps[i], errs[i] = c.get(fmt.Sprintf("w%d", i), params) }()
	}
	wg.Wait()
	built := 0
	var waits []string
	for i, r := range reps {
		if errs[i] != nil {
			fail(name, "w%d: %v", i, errs[i])
			return
		}
		g := c.h.got(r.Lease)
		if g.Built {
			built++
		}
		waits = append(waits, fmt.Sprintf("%s %s", map[bool]string{true: "built", false: "waited"}[g.Built], g.Waited.Round(time.Millisecond)))
	}
	if built != 1 {
		fail(name, "%d builds for one key, want 1 (%v)", built, waits)
		return
	}
	pass(name, "%d concurrent gets of one new key: 1 build, %d served from it (%s)", n, n-1, strings.Join(waits, "; "))
	for _, r := range reps {
		c.rm(r.Lease)
	}
}

func (c *checks) gc(name string) {
	var keys []core.Hash
	var first core.LeaseID
	family := ""
	for i := range 4 {
		r, err := c.get(fmt.Sprintf("gc%d", i), map[string]any{"major": "17", "comment": c.unique("gc")})
		if err != nil {
			fail(name, "%v", err)
			return
		}
		tpl := templateOf(c.h.lease(r.Lease))
		keys, family = append(keys, tpl.Key), tpl.Family
		if i == 0 {
			first = r.Lease
		} else {
			c.rm(r.Lease)
		}
	}
	stored, err := c.h.store.Stored()
	if err != nil {
		fail(name, "%v", err)
		return
	}
	var have []core.Hash
	for _, s := range stored {
		if s.Family == family {
			have = append(have, s.Key)
		}
	}
	want := []core.Hash{keys[3], keys[2], keys[1]}
	if fmt.Sprint(have) != fmt.Sprint(want) {
		fail(name, "family %s keeps %v, want the newest three %v", family, have, want)
		return
	}
	l := c.h.lease(first)
	out, err := exec.Command(string(c.tcs["17"].Bin)+"/psql", "-h", filepath.Join(c.root, string(l.Key), "sock"), "-p", portOf(l), "-U", "postgres", "-XAtc", "select 1").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "1" {
		fail(name, "the lease of the evicted template: %v %s", err, out)
		return
	}
	pass(name, "after 4 builds in family %s the store keeps the newest 3; %s, cloned from the evicted one, still serves", family, first)
	c.rm(first)
}

func templateOf(l *core.Lease) core.Template {
	for _, st := range l.Plan.Steps {
		if t, ok := st.(core.Template); ok {
			return t
		}
	}
	return core.Template{}
}

func portOf(l *core.Lease) string {
	for i, st := range l.Plan.Steps {
		if p, ok := st.(core.Port); ok && p.Name == "pg" {
			return strconv.Itoa(int(l.Runs[i].(core.PortClaimed).Port))
		}
	}
	return ""
}

// ---------- 7: clone timings ----------

func (c *checks) clones(name, sizes string) {
	before := failed
	failed = false
	defer func() { failed = failed || before }()
	fmt.Printf("  %-7s %-9s %-9s %-5s %-22s %-22s\n", "rows", "template", "build", "mode", "clone p50 (min-max)", "get to ready p50 (min-max)")
	for _, s := range strings.Split(sizes, ",") {
		rows, _ := strconv.Atoi(s)
		params := map[string]any{"major": "17", "extensions": "vector", "comment": c.unique("clones")}
		if rows > 0 {
			params["template"] = map[string]any{
				"run": []any{"sh", "-c", fmt.Sprintf(`psql "$DATABASE_URL" -X -q -c "create table fill as select g, repeat('x', 900) as pad from generate_series(1, %d) g"`, rows)},
				"env": map[string]any{"DATABASE_URL": "${url}"},
			}
		}
		var clone, ready []time.Duration
		var mode core.CloneMode
		var size int64
		var build time.Duration
		var last core.Reply
		for i := range 6 { // the first builds; five clone what it stored
			r, err := c.get(fmt.Sprintf("t%d", i), params)
			if err != nil {
				fail(name, "%d rows: %v", rows, err)
				return
			}
			g := c.h.got(r.Lease)
			if i == 0 {
				size = du(filepath.Join(string(c.h.store.Dir), string(templateOf(c.h.lease(r.Lease)).Key), "cluster"))
				build = c.h.readyAt[r.Lease]
			} else {
				clone, ready, mode = append(clone, g.Clone), append(ready, c.h.readyAt[r.Lease]), g.Mode
			}
			last = r
		}
		if rows > 0 { // the clone holds every row: the work happened
			out, err := exec.Command(string(c.tcs["17"].Bin)+"/psql", exports(last)["url.postgres"], "-XAtc", "select count(*) from fill").CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != strconv.Itoa(rows) {
				fail(name, "the last clone of the %d-row template counts %q (%v)", rows, out, err)
			}
		}
		for _, id := range slices.Clone(c.made) {
			c.rm(id)
		}
		fmt.Printf("  %-7d %-9s %-9s %-5s %-22s %-22s\n", rows, fmt.Sprintf("%d MB", size>>20), build.Round(10*time.Millisecond), mode, spread(clone), spread(ready))
		if size >= 321<<20 {
			fail(name, "the %d-row template is %d MB, not below 321 MB", rows, size>>20)
		}
	}
	if !failed {
		pass(name, "five clones of each template timed; each holds its rows")
	}
}

func spread(ds []time.Duration) string {
	if len(ds) == 0 {
		return "-"
	}
	s := slices.Clone(ds)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	ms := func(d time.Duration) string { return strconv.FormatFloat(float64(d.Microseconds())/1000, 'f', 1, 64) }
	return fmt.Sprintf("%s ms (%s-%s)", ms(s[len(s)/2]), ms(s[0]), ms(s[len(s)-1]))
}

// du is the bytes the folder's files hold.
func du(dir string) int64 {
	var n int64
	filepath.Walk(dir, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && !fi.IsDir() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// ---------- ipcs ----------

type ipcID struct {
	kind byte
	id   int64
}

// diff lists the ids in a and not in b.
func diff(a, b map[ipcID]bool) []string {
	var out []string
	for id := range a {
		if !b[id] {
			out = append(out, fmt.Sprintf("%c %d", id.kind, id.id))
		}
	}
	sort.Strings(out)
	return out
}

// snapshot is every SysV segment and semaphore set ipcs shows.
func snapshot() map[ipcID]bool {
	out, err := exec.Command("ipcs", "-m", "-s").Output()
	if err != nil {
		fmt.Fprintln(os.Stderr, "l5check: ipcs:", err)
		os.Exit(2)
	}
	return parseIpcs(string(out))
}
