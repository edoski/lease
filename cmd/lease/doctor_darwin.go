//go:build darwin

package main

import (
	"bytes"
	stdctx "context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
)

// activation: the LaunchAgent's plist, and launchd knows the job.
func activation(_ core.AbsPath, label string) []finding {
	plist := filepath.Join(agentsDir(), label+".plist")
	var out []finding
	if _, err := os.Stat(plist); err != nil {
		out = append(out, fix("launch agent "+plist, err.Error(), "lease setup --label "+label))
	} else {
		out = append(out, ok("launch agent "+plist))
	}
	target := fmt.Sprintf("gui/%d/%s", os.Getuid(), label)
	if err := exec.Command("launchctl", "print", target).Run(); err != nil {
		out = append(out, fix("launchd job "+target, "launchctl print: "+err.Error(), "lease setup --label "+label))
	} else {
		out = append(out, ok("launchd job "+target))
	}
	return out
}

// appRoot is Apple container's data folder.
func appRoot() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library", "Application Support", "com.apple.container")
}

// engine: Apple container on PATH, and the kernel its system start needs,
// read from its data folder without starting anything.
func engine() []finding {
	bin, err := lookExe("container")
	if err != nil {
		return []finding{fix("container", "not on PATH", "lease setup container")}
	}
	out := []finding{ok("container " + bin)}
	kernel := filepath.Join(appRoot(), "kernels", "default.kernel-arm64")
	if fi, err := os.Stat(kernel); err != nil || !fi.Mode().IsRegular() {
		out = append(out, fix("container kernel", kernel+" is missing", "lease setup container"))
	} else {
		real, _ := filepath.EvalSymlinks(kernel)
		out = append(out, ok("container kernel "+filepath.Base(real)))
	}
	return out
}

// sysvIDs reads the user's segments and semaphore sets from ipcs -a:
//
//	m ID KEY MODE OWNER GROUP CREATOR CGROUP NATTCH SEGSZ CPID LPID ATIME DTIME CTIME
//	s ID KEY MODE OWNER GROUP CREATOR CGROUP NSEMS OTIME CTIME
func sysvIDs() ([]ipcID, error) {
	me := os.Getenv("USER")
	if me == "" {
		me, _ = output("id", "-un")
	}
	s, err := output("ipcs", "-m", "-s", "-a")
	if err != nil {
		return nil, err
	}
	var out []ipcID
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 9 || (f[0] != "m" && f[0] != "s") || f[4] != me {
			continue
		}
		id, err1 := strconv.ParseInt(f[1], 10, 64)
		key, err2 := strconv.ParseUint(strings.TrimPrefix(f[2], "0x"), 16, 32)
		if err1 != nil || err2 != nil {
			continue
		}
		i := ipcID{kind: f[0][0], key: int64(int32(uint32(key))), id: id}
		if i.kind == 'm' && len(f) >= 11 {
			i.nattch, _ = strconv.Atoi(f[8])
			i.cpid, _ = strconv.Atoi(f[10])
		}
		out = append(out, i)
	}
	return out, nil
}

// cwds is every working directory of the user's processes, from lsof.
func cwds() map[int]string {
	s, _ := output("lsof", "-a", "-u", strconv.Itoa(os.Getuid()), "-d", "cwd", "-n", "-Fpn")
	out := map[int]string{}
	pid := 0
	for _, line := range strings.Split(s, "\n") {
		switch {
		case strings.HasPrefix(line, "p"):
			pid, _ = strconv.Atoi(line[1:])
		case strings.HasPrefix(line, "n") && pid > 0:
			out[pid] = line[1:]
		}
	}
	return out
}

// foreignContainers lists Apple containers without lease's mark. A running
// system is asked; a stopped one is not started: its containers are read
// from its data folder.
func foreignContainers(leases map[core.LeaseID]bool) []finding {
	if _, err := lookExe("container"); err != nil {
		return []finding{ok("apple containers: no engine")}
	}
	st, _ := output("container", "system", "status", "--format", "json")
	var status struct {
		Status string `json:"status"`
	}
	if json.Unmarshal([]byte(st), &status) == nil && status.Status == "running" {
		s, err := output("container", "ls", "-a", "--format", "json")
		if err != nil {
			return []finding{fix("apple containers", "container ls -a: "+err.Error(), "container ls -a")}
		}
		var api []struct {
			Configuration struct {
				ID     string            `json:"id"`
				Labels map[string]string `json:"labels"`
			} `json:"configuration"`
			Status struct {
				State string `json:"state"`
			} `json:"status"`
		}
		if err := json.Unmarshal([]byte(s), &api); err != nil {
			return []finding{fix("apple containers", "container ls -a: "+err.Error(), "container ls -a")}
		}
		objs := make([]listed, len(api))
		for i, a := range api {
			objs[i] = listed{name: a.Configuration.ID, state: a.Status.State, labels: a.Configuration.Labels, labelsRead: true}
		}
		return unmarked("apple", "container rm -f", objs, leases)
	}
	ents, _ := os.ReadDir(filepath.Join(appRoot(), "containers"))
	var objs []listed
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		o := listed{name: e.Name(), state: "system stopped"}
		o.labels, o.labelsRead = labelsOnDisk(filepath.Join(appRoot(), "containers", e.Name()))
		objs = append(objs, o)
	}
	return unmarked("apple", "container system start && container rm -f", objs, leases)
}

// labelsOnDisk looks for a container's labels in the JSON files of its
// folder, at the top or under "configuration" (inferred: 1.7.1's on-disk
// layout is undocumented).
func labelsOnDisk(dir string) (map[string]string, bool) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var doc struct {
			Labels        map[string]string `json:"labels"`
			Configuration struct {
				Labels map[string]string `json:"labels"`
			} `json:"configuration"`
		}
		if json.Unmarshal(b, &doc) != nil {
			continue
		}
		if doc.Labels != nil {
			return doc.Labels, true
		}
		if doc.Configuration.Labels != nil {
			return doc.Configuration.Labels, true
		}
	}
	return nil, false
}

// launchdStrays: launchd jobs whose plist or loaded definition names the
// lease root, besides lease's own (§9.1, §5.4: eve's --launchd heal).
func launchdStrays(root core.AbsPath, label string) []finding {
	var out []finding
	seen := map[string]bool{label: true}
	plists, _ := filepath.Glob(filepath.Join(agentsDir(), "*.plist"))
	for _, p := range plists {
		name := strings.TrimSuffix(filepath.Base(p), ".plist")
		b, err := os.ReadFile(p)
		if seen[name] || err != nil || !namesPath(b, string(root)) {
			continue
		}
		seen[name] = true
		out = append(out, fix("launchd job "+name, p+" names "+string(root), fmt.Sprintf("launchctl bootout gui/%d/%s && rm %s", os.Getuid(), name, p)))
	}
	domain := fmt.Sprintf("gui/%d", os.Getuid())
	list, _ := output("launchctl", "print", domain)
	in := false
	for _, line := range strings.Split(list, "\n") {
		t := strings.TrimSpace(line)
		switch {
		case t == "services = {":
			in = true
			continue
		case in && t == "}":
			in = false
		}
		f := strings.Fields(t)
		if !in || len(f) != 3 {
			continue
		}
		name := f[2]
		if seen[name] || strings.HasPrefix(name, "com.apple.") || strings.HasPrefix(name, "application.") {
			continue
		}
		seen[name] = true
		def, _ := exec.Command("launchctl", "print", domain+"/"+name).Output()
		if namesPath(def, string(root)) {
			out = append(out, fix("launchd job "+name, "its definition names "+string(root), "launchctl bootout "+domain+"/"+name))
		}
	}
	if len(out) == 0 {
		out = append(out, ok("launchd: no job names "+string(root)+" but "+label))
	}
	return out
}

// namesPath reports whether b holds path whole: not as the start of a
// longer name such as path + "-old".
func namesPath(b []byte, path string) bool {
	for i := 0; ; {
		j := bytes.Index(b[i:], []byte(path))
		if j < 0 {
			return false
		}
		end := i + j + len(path)
		if end == len(b) || bytes.IndexByte([]byte("/<\"' \n\t;:"), b[end]) >= 0 {
			return true
		}
		i = end
	}
}

// spotlight warns about each folder Spotlight indexes as it changes: one
// whose files changed in the last day show up in mdfind, the cost that
// matters (indexing churn during builds). A quiet folder reads ok whether
// or not it is excluded. Spotlight's exclusion list itself needs root. owned are
// lease's own folders, fixed by a .noindex name; others are added by hand
// to Search Privacy.
func spotlight(owned, others []string) []finding {
	var out []finding
	check := func(p, next string) {
		if _, err := os.Stat(p); err != nil {
			if !slices.Contains(owned, p) {
				out = append(out, fix("spotlight "+p, err.Error(), "fix the path in [spotlight] check"))
			}
			return
		}
		ctx, cancel := stdctx.WithTimeout(stdctx.Background(), 20*time.Second)
		defer cancel()
		b, err := exec.CommandContext(ctx, "mdfind", "-onlyin", p, "kMDItemFSContentChangeDate >= $time.today(-1)").Output()
		if err != nil {
			out = append(out, fix("spotlight "+p, "mdfind: "+err.Error(), "mdutil -s /"))
			return
		}
		var hits []string
		for _, l := range strings.Split(string(b), "\n") {
			if l != "" {
				hits = append(hits, l)
			}
		}
		if len(hits) == 0 {
			out = append(out, ok("spotlight: no file changed in the last day is indexed under "+p))
			return
		}
		out = append(out, fix("spotlight "+p, fmt.Sprintf("indexes it: %d files changed in the last day, such as %s", len(hits), hits[0]), next))
	}
	for _, p := range owned {
		check(p, "move it under a folder whose name ends in .noindex, and set [workspace] root or LEASE_ROOT to it")
	}
	for _, p := range others {
		check(p, "add "+p+" once in System Settings > Spotlight > Search Privacy")
	}
	return out
}

// restartDaemon is the command that restarts the daemon under label; its
// socket starts it again on the next call.
func restartDaemon(label string) string { return "launchctl kill TERM gui/$(id -u)/" + label }
