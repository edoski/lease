package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/daemon"
	"github.com/edoski/lease/daemon/machine"
	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/pg"
	"github.com/edoski/lease/platform"
	"github.com/edoski/lease/wire"
)

// finding is one line of lease doctor: ok when problem is "".
type finding struct{ what, problem, next string }

func ok(what string) finding { return finding{what: what} }

func fix(what, problem, next string) finding { return finding{what, problem, next} }

func (f finding) String() string {
	if f.problem == "" {
		return "ok " + f.what
	}
	return "fix " + f.what + ": " + f.problem + "; next: " + f.next
}

// doctor is `lease doctor [--strays] [--label L]`: a read-only report for
// Edo, one line per finding. It removes, stops and changes nothing. It exits
// 0 when every line is ok, 1 otherwise.
func doctor(args []string) int {
	label, strays := "", false
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case a == "--label" && i+1 < len(args):
			i++
			label = args[i]
		case a == "--strays":
			strays = true
		default:
			refused("bad params", "lease doctor [--strays] [--label L]")
		}
	}
	root, err := config.Root()
	if err != nil {
		fmt.Println(fix("root", err.Error(), "unset LEASE_ROOT or make it absolute"))
		return 1
	}
	var out []finding
	report := func(fs ...finding) {
		for _, f := range fs {
			fmt.Println(f)
		}
		out = append(out, fs...)
	}
	setupCmd := "lease setup"
	if label != "" {
		setupCmd += " --label " + label
	}
	report(activation(root, labelOr(label))...)
	report(socketChecks(root, setupCmd)...)
	cfg, cfgErr := config.Load(root)
	if cfgErr != nil {
		report(fix("config", cfgErr.Error(), "edit "+config.Path(root)))
		cfg = &config.Config{}
	} else {
		report(configChecks(root, cfg)...)
	}
	report(pgChecks(cfg)...)
	report(engine()...)
	report(workspaceChecks(root, cfg)...)
	report(spotlight(spotlightPaths(root, cfg))...)

	ids, idErr := sysvIDs()
	procs, psErr := procTable()
	var ask []int
	var cwds map[int]string
	if strays {
		ask = postmasters(procs)
		cwds = cwdsIn(root)
		for pid := range cwds {
			if !slices.Contains(ask, pid) {
				ask = append(ask, pid)
			}
		}
		sort.Ints(ask)
	}
	rep, derr := askDaemon(root, cfg, cfgErr, ask)
	if rf, isRf := derr.(*core.Refusal); isRf && rf.Next != "" { // the wire carries its next resolved
		report(fix("daemon", string(rf.Class)+": "+rf.Cause, rf.Next))
	} else if derr != nil {
		report(fix("daemon", derr.Error(), setupCmd))
	} else {
		report(ok(fmt.Sprintf("daemon pid %d, %d leases", rep.Pid, rep.Leases)))
		if rep.Torn != "" {
			report(fix("journal", "this activation "+rep.Torn, "nothing to repair in the journal; read the copy, then delete it"))
		}
		report(folderStrays(root, rep)...)
		report(slotHolders(rep.Slots, machine.HandleOf, restartDaemon(labelOr(label)))...)
		report(unanswered(rep)...)
	}
	switch {
	case idErr != nil:
		report(fix("sysv ids", idErr.Error(), "ipcs -a"))
	case derr != nil:
		report(fix("sysv ids", "not checked without the daemon's records", setupCmd))
	default:
		report(sysvStrays(ids, rep.SysV, strays)...)
	}
	if strays {
		switch {
		case psErr != nil:
			report(fix("processes", psErr.Error(), "ps -A"))
		case derr != nil:
			report(fix("processes", "membership not checked without the daemon", setupCmd))
		default:
			report(procStrays(root, procs, cwds, rep.Members)...)
		}
		report(colimaProfiles()...)
		var leases map[core.LeaseID]bool // nil: the daemon did not answer
		if derr == nil {
			leases = map[core.LeaseID]bool{}
			for _, id := range rep.IDs {
				leases[id] = true
			}
		}
		report(foreignContainers(leases)...)
		report(launchdStrays(root, labelOr(label))...)
	}
	for _, f := range out {
		if f.problem != "" {
			return 1
		}
	}
	return 0
}

// ---------- activation and config ----------

// socketChecks: the socket the activation made, mode 0600 in a 0700 root.
func socketChecks(root core.AbsPath, setupCmd string) []finding {
	var out []finding
	if fi, err := os.Stat(string(root)); err != nil {
		out = append(out, fix("root "+string(root), err.Error(), setupCmd))
	} else if fi.Mode().Perm() != 0o700 {
		out = append(out, fix("root "+string(root), fmt.Sprintf("mode %#o, not 0700", fi.Mode().Perm()), "chmod 700 "+string(root)))
	} else {
		out = append(out, ok("root "+string(root)+" mode 0700"))
	}
	sock := config.Socket(root)
	switch fi, err := os.Lstat(sock); {
	case err != nil:
		out = append(out, fix("socket "+sock, err.Error(), setupCmd))
	case fi.Mode().Type() != os.ModeSocket:
		out = append(out, fix("socket "+sock, "not a socket", setupCmd))
	case fi.Mode().Perm() != 0o600:
		out = append(out, fix("socket "+sock, fmt.Sprintf("mode %#o, not 0600", fi.Mode().Perm()), setupCmd))
	default:
		out = append(out, ok("socket "+sock+" mode 0600"))
	}
	return out
}

func configChecks(root core.AbsPath, cfg *config.Config) []finding {
	path := config.Path(root)
	out := []finding{ok("config " + path)}
	for _, s := range cfg.Owner.Sources {
		fi, err := os.Stat(s)
		switch {
		case err != nil:
			out = append(out, fix("owner source "+s, err.Error(), "edit [owner] sources in "+path))
		case fi.IsDir() || fi.Mode().Perm()&0o111 == 0:
			out = append(out, fix("owner source "+s, "not an executable file", "chmod +x "+s))
		default:
			out = append(out, ok("owner source "+s))
		}
	}
	names := false
	for _, t := range cfg.Owner.From {
		os.Expand(t, func(k string) string {
			names = names || k == "LEASE_OWNER"
			return ""
		})
	}
	if names {
		out = append(out, ok("[owner] from names $LEASE_OWNER"))
	} else {
		out = append(out, fix("[owner] from", fmt.Sprintf("%q does not name $LEASE_OWNER", cfg.Owner.From), `add "$LEASE_OWNER" to [owner] from in `+path))
	}
	return out
}

// pgChecks probes each [pg.bin] major, or the packaged ones, as the daemon
// does, and wants pgvector beside each.
func pgChecks(cfg *config.Config) []finding {
	bins := pg.Bins(cfg.PG.Bin)
	if len(bins) == 0 {
		return []finding{fix("pg", "no [pg.bin] and no packaged major", "lease setup pg 17")}
	}
	majors := make([]string, 0, len(bins))
	for m := range bins {
		majors = append(majors, m)
	}
	sort.Strings(majors)
	// a packaged major without pgvector is dropped by naming the majors
	// wanted in [pg.bin]; one named there by removing it
	next := "lease setup pg 17, so [pg.bin] names the majors to use"
	if len(cfg.PG.Bin) > 0 {
		next = "remove it from [pg.bin], or install its pgvector"
	}
	var out []finding
	for _, m := range majors {
		tc, err := pg.Probe(m, core.AbsPath(bins[m]))
		switch v, vec := tc.Ext["vector"]; {
		case err != nil:
			out = append(out, fix("pg "+m, err.Error(), "lease setup pg "+m))
		case !vec:
			out = append(out, fix("pg "+m, fmt.Sprintf("%s at %s has no pgvector", tc.Version, tc.Bin), next))
		default:
			out = append(out, ok(fmt.Sprintf("pg %s: %s at %s, pgvector %s", m, tc.Version, tc.Bin, v)))
		}
	}
	return out
}

// ---------- the daemon's part ----------

// askDaemon dials the socket, which activates the daemon, and reads its
// report: its records, and which of ask are members.
func askDaemon(root core.AbsPath, cfg *config.Config, cfgErr error, ask []int) (view.DoctorReport, error) {
	var rep view.DoctorReport
	if cfgErr != nil {
		return rep, errors.New("not asked: the daemon cannot start with this config")
	}
	c := &client{root: root, cfg: cfg}
	if err := c.dial(); err != nil {
		return rep, err
	}
	defer c.conn.Close()
	r := c.do(&wire.Request{Op: wire.OpDoctor, Pids: ask}, nil, nil)
	if r.Refusal != nil {
		return rep, r.Refusal
	}
	err := json.Unmarshal(r.Body, &rep)
	return rep, err
}

// unanswered flags each lease whose owner no owner source can answer
// (§5.3): nothing reads its owner ended, so only its idle bound, or a
// remove by hand, ever ends it.
func unanswered(rep view.DoctorReport) []finding {
	var out []finding
	for _, u := range rep.Unanswered {
		ends := fmt.Sprintf("shed once its owner's leases sit unused %s, deleted after", daemon.UnansweredIdle)
		if !rep.Reaps {
			ends = "nothing ends it: [owner] acting names no scheme"
		}
		out = append(out, fix(fmt.Sprintf("lease %s (%s)", u.Lease, u.Name), fmt.Sprintf("owner %s: %s; unused %s; %s", u.Owner, u.Why, u.Unused, ends),
			fmt.Sprintf("LEASE_OWNER='%s' lease rm %s removes it now", u.Owner, u.Lease)))
	}
	return out
}

// slotHolders flags each stale holder of a named slot (§4.4, I23): one
// whose CLI is gone, which the daemon's watch ends at once, so its record
// outlived it; one whose owner reads Ended, which the batch that read it
// ends; and one whose owner its source cannot answer for, so its owner's
// settling would not free the slot.
func slotHolders(holds []view.SlotHold, handleOf func(int) (core.ProcHandle, bool), restart string) []finding {
	var out []finding
	for _, h := range holds {
		what := fmt.Sprintf("slot %s", h.Slot)
		waiting := ""
		if h.Waiting > 0 {
			waiting = fmt.Sprintf(", %d waiting", h.Waiting)
		}
		cur, alive := handleOf(h.CLI.Pid)
		switch {
		case !alive || cur.StartUs != h.CLI.StartUs:
			out = append(out, fix(what, fmt.Sprintf("stale holder: call %s (%s) still holds it, but its CLI is gone%s", h.Call, h.Run, waiting),
				restart+"; a daemon start ends every call whose CLI is gone, and the slot frees"))
		case h.Ended:
			out = append(out, fix(what, fmt.Sprintf("stale holder: call %s (%s) still holds it, but its owner reads ended%s", h.Call, h.Run, waiting),
				"lease why "+string(h.Call)+"; then "+restart))
		case h.Unknown != "":
			out = append(out, fix(what, fmt.Sprintf("holder call %s (%s): its owner reads unknown (%s), so its settling would not free the slot%s", h.Call, h.Run, h.Unknown, waiting),
				"lease doctor's owner lines name the source; the slot frees when the run exits"))
		default:
			out = append(out, ok(fmt.Sprintf("%s: held by call %s (%s)%s", what, h.Call, h.Run, waiting)))
		}
	}
	return out
}

func folderStrays(root core.AbsPath, rep view.DoctorReport) []finding {
	if len(rep.Strays) == 0 {
		return []finding{ok("lease folders: no stray")}
	}
	var out []finding
	for _, k := range rep.Strays {
		dir := filepath.Join(string(root), string(k))
		out = append(out, fix("stray folder "+dir, "no lease and no plan.json", "rm -rf "+dir))
	}
	return out
}

// ---------- SysV ids ----------

// ipcID is one SysV id the user owns. cpid is a segment's creator; 0 for a
// set, whose creator ipcs does not show.
type ipcID struct {
	kind         byte // 'm' or 's'
	key, id      int64
	nattch, cpid int
}

// cluster is a segment and the sets whose keys run upward from its key
// without a gap: how PostgreSQL lays out one cluster's ids (P2). seg is nil
// for sets with no segment below them.
type cluster struct {
	seg  *ipcID
	sets []ipcID
}

// sysvStrays lists the user's ids no lease recorded, by cluster. One whose
// segment nothing holds (no attach, its creator gone) is orphaned and always
// listed; with --strays every unrecorded id is.
func sysvStrays(ids []ipcID, recorded []core.SysVID, all bool) []finding {
	rec := map[[2]int64]bool{}
	for _, r := range recorded {
		rec[[2]int64{int64(r.Kind), r.ID}] = true
	}
	segs, sets := map[int64]ipcID{}, map[int64]bool{}
	for _, i := range ids {
		if i.kind == 'm' {
			segs[i.key] = i
		} else {
			sets[i.key] = true
		}
	}
	// a group is keyed by its segment's key, or by its lowest set's
	type gkey struct {
		seg bool
		key int64
	}
	groups := map[gkey]*cluster{}
	group := func(k gkey) *cluster {
		if groups[k] == nil {
			groups[k] = &cluster{}
		}
		return groups[k]
	}
	for _, i := range ids {
		if i.kind == 'm' {
			seg := i
			group(gkey{true, i.key}).seg = &seg
			continue
		}
		k := gkey{false, i.key}
		for b := i.key - 1; i.key-b <= 256; b-- {
			if _, ok := segs[b]; ok {
				k = gkey{true, b}
				break
			}
			if !sets[b] {
				break
			}
			k.key = b
		}
		group(k).sets = append(group(k).sets, i)
	}
	keys := make([]gkey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b gkey) int { return cmp.Compare(a.key, b.key) })
	var out []finding
	shown, live := 0, 0
	for _, k := range keys {
		g := groups[k]
		var left []ipcID
		if g.seg != nil && !rec[[2]int64{'m', g.seg.id}] {
			left = append(left, *g.seg)
		}
		for _, s := range g.sets {
			if !rec[[2]int64{'s', s.id}] {
				left = append(left, s)
			}
		}
		if len(left) == 0 {
			continue
		}
		held := g.seg != nil && (g.seg.nattch > 0 || alive(g.seg.cpid))
		if held {
			live++
		}
		if g.seg == nil && !all {
			continue // a set with no segment: no way to tell if it is held
		}
		if held && !all {
			continue
		}
		shown++
		// A segment's creator and attach count are read; a set's creator
		// is not (ipcs does not show it), so a set is named, never offered
		// for removal: a nearby live cluster's sets can join the key run.
		var seg *ipcID
		var setIDs []string
		for _, i := range left {
			if i.kind == 'm' {
				seg = &i
			} else {
				setIDs = append(setIDs, strconv.FormatInt(i.id, 10))
			}
		}
		var parts []string
		if seg != nil {
			parts = append(parts, fmt.Sprintf("segment %d", seg.id))
		}
		if len(setIDs) > 0 {
			parts = append(parts, "semaphore sets "+strings.Join(setIDs, " "))
		}
		what := fmt.Sprintf("sysv key %#x", uint32(int32(k.key)))
		ids := strings.Join(parts, " and ")
		const verify = "check each set's creator, then ipcrm -s <id>"
		switch {
		case held:
			out = append(out, fix(what, fmt.Sprintf("%d ids no lease recorded, held: attached %d, creator pid %d", len(left), g.seg.nattch, g.seg.cpid), "lease why "+strconv.Itoa(g.seg.cpid)))
		case seg == nil:
			out = append(out, fix(what, ids+" no lease recorded, with no live segment below them", verify))
		default:
			next := fmt.Sprintf("ipcrm -m %d", seg.id)
			if len(setIDs) > 0 {
				next += "; " + verify
			}
			out = append(out, fix(what, fmt.Sprintf("%s orphaned: nothing attached, creator pid %d gone, no lease recorded", ids, seg.cpid), next))
		}
	}
	if shown == 0 {
		line := fmt.Sprintf("sysv ids: %d of the user's, none orphaned", len(ids))
		if live > 0 {
			line += fmt.Sprintf(" (%d live clusters no lease recorded: lease doctor --strays)", live)
		}
		out = append(out, ok(line))
	}
	return out
}

// alive: pid runs (or runs as another user).
func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// ---------- processes ----------

type proc struct {
	pid, ppid int
	comm      string
}

// procTable is every process: pid, parent and command.
func procTable() (map[int]proc, error) {
	s, err := output("ps", "-A", "-o", "pid=,ppid=,comm=")
	if err != nil {
		return nil, err
	}
	out := map[int]proc{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil {
			continue
		}
		out[pid] = proc{pid: pid, ppid: ppid, comm: strings.Join(f[2:], " ")}
	}
	return out, nil
}

func isPostgres(p proc) bool { b := filepath.Base(p.comm); return b == "postgres" || b == "postmaster" }

// postmasters: postgres processes whose parent is not postgres.
func postmasters(procs map[int]proc) []int {
	var out []int
	for pid, p := range procs {
		if isPostgres(p) && !isPostgres(procs[p.ppid]) {
			out = append(out, pid)
		}
	}
	return out
}

// cwdsIn is every process of the user's whose working directory is in a
// lease folder or a call folder under root.
func cwdsIn(root core.AbsPath) map[int]string {
	out := map[int]string{}
	for pid, cwd := range cwds() {
		if _, in := platform.MarkOfTmp(root, cwd); in && pid != os.Getpid() {
			out[pid] = cwd
		}
	}
	return out
}

// procStrays: postmasters no lease owns, and processes in a lease folder
// that are no member (§11 risk 4).
func procStrays(root core.AbsPath, procs map[int]proc, cwds map[int]string, members map[int]string) []finding {
	var out []finding
	pms := postmasters(procs)
	sort.Ints(pms)
	for _, pid := range pms {
		if members[pid] != "" {
			continue
		}
		args, _ := output("ps", "-ww", "-o", "args=", "-p", strconv.Itoa(pid))
		data := flagValue(args, "-D")
		next := "lease why " + strconv.Itoa(pid)
		if data != "" {
			ctl := "pg_ctl"
			if filepath.IsAbs(procs[pid].comm) {
				ctl = filepath.Join(filepath.Dir(procs[pid].comm), "pg_ctl")
			}
			next = ctl + " stop -D " + data
		} else {
			data = "unknown"
		}
		out = append(out, fix(fmt.Sprintf("postmaster pid %d", pid), "no lease owns it, data "+data, next))
	}
	if len(pms) > 0 && len(out) == 0 {
		out = append(out, ok(fmt.Sprintf("postmasters: %d, every one a lease's", len(pms))))
	} else if len(pms) == 0 {
		out = append(out, ok("postmasters: none runs"))
	}
	pids := make([]int, 0, len(cwds))
	for pid := range cwds {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	n := 0
	for _, pid := range pids {
		if members[pid] != "" || isPostgres(procs[pid]) {
			continue // a postmaster's line is above; its children follow it
		}
		n++
		out = append(out, fix(fmt.Sprintf("pid %d (%s)", pid, filepath.Base(procs[pid].comm)), "works in "+cwds[pid]+" but is no member of a lease or call", "lease why "+strconv.Itoa(pid)))
	}
	if n == 0 {
		out = append(out, ok(fmt.Sprintf("processes in lease folders: %d, every one a member", len(pids))))
	}
	return out
}

// flagValue reads "-D dir" or "-Ddir" from a command line.
func flagValue(args, flag string) string {
	f := strings.Fields(args)
	for i, a := range f {
		if a == flag && i+1 < len(f) {
			return f[i+1]
		}
		if v, ok := strings.CutPrefix(a, flag); ok && v != "" {
			return v
		}
	}
	return ""
}

// colimaProfiles: lease uses no Colima (§9.1).
func colimaProfiles() []finding {
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".colima")
	ents, _ := os.ReadDir(dir)
	var out []finding
	for _, e := range ents {
		if e.IsDir() && !strings.HasPrefix(e.Name(), "_") {
			out = append(out, fix("colima profile "+e.Name(), "lease uses no Colima", "colima delete "+e.Name()))
		}
	}
	if len(out) == 0 {
		out = append(out, ok("colima: no profile"))
	}
	return out
}

// unmarked turns a container listing into findings: one per container
// without lease's mark label, and one per container whose mark names a
// lease the daemon no longer holds, which nothing would ever remove
// (edoski/lease#13). leases is nil when the daemon did not answer.
func unmarked(engine, rm string, objs []listed, leases map[core.LeaseID]bool) []finding {
	var out []finding
	for _, o := range objs {
		problem := "no " + container.LabelMark + " label"
		switch {
		case !o.labelsRead:
			problem = "its labels could not be read while the engine is stopped"
		case o.labels[container.LabelMark] != "":
			m, ok := container.ParseMark(o.labels[container.LabelMark])
			switch {
			case !ok:
				problem = "its " + container.LabelMark + " label " + o.labels[container.LabelMark] + " names no lease"
			case leases == nil:
				problem = "its lease " + string(m.ID) + " not checked without the daemon"
			case leases[m.ID]:
				continue
			default:
				problem = "its lease " + string(m.ID) + " is gone"
			}
		}
		out = append(out, fix(engine+" container "+o.name, problem+" ("+o.state+")", rm+" "+o.name))
	}
	if len(out) == 0 {
		out = append(out, ok(fmt.Sprintf("%s containers: %d, every one a lease's", engine, len(objs))))
	}
	return out
}

type listed struct {
	name, state string
	labels      map[string]string
	labelsRead  bool
}
