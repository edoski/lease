// Command fsyncbench times the journal's two writes on this machine's disk:
// a record appended without fsync (a ready get's epoch bump) and a record
// appended then fsynced (before a destructive effect or a new driver object).
// The record is eve's sandbox lease, frozen from recipes/eve.lease.toml.
//
//	go run ./scripts/fsyncbench -dir ~/.lease-bench -n 1000 -runs 3
//
// os.File.Sync is fsync(2) on Linux and F_FULLFSYNC on darwin.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

func main() {
	dir := flag.String("dir", "", "a folder on the disk to measure; the bench works in a new folder inside it")
	n := flag.Int("n", 1000, "appends per mode per run")
	runs := flag.Int("runs", 3, "runs, alternating the two modes")
	flag.Parse()
	if *dir == "" {
		fail("-dir is required")
	}
	work, err := os.MkdirTemp(*dir, "lease-fsyncbench-")
	check(err)
	defer os.RemoveAll(work)
	l := eveLease()
	path := filepath.Join(work, "journal")
	fmt.Printf("%s/%s, record %d bytes, %d appends per mode per run\n", runtime.GOOS, runtime.GOARCH, len(journal.EncodeLease(&l)), *n)
	for r := 1; r <= *runs; r++ {
		for _, sync := range []bool{false, true} {
			os.Remove(path)
			log, _, _, err := journal.Open(path)
			check(err)
			load := uptime()
			d := make([]time.Duration, *n)
			for i := range d {
				l.Epoch++
				t := time.Now()
				check(log.Append([]core.Effect{core.JournalLease{Lease: l, Sync: sync}}, sync))
				d[i] = time.Since(t)
			}
			check(log.Close())
			slices.Sort(d)
			mode := "append"
			if sync {
				mode = "append+fsync"
			}
			over := 0
			for _, x := range d {
				if x > 20*time.Millisecond {
					over++
				}
			}
			fmt.Printf("run %d %-13s p50 %7.3f ms  p90 %7.3f ms  p99 %7.3f ms  max %7.3f ms  >20ms %d  load %s → %s\n",
				r, mode, ms(d[len(d)/2]), ms(d[len(d)*9/10]), ms(d[len(d)*99/100]), ms(d[len(d)-1]), over, load, uptime())
		}
	}
}

// eveLease is eve's sandbox, frozen and recorded ready with its steps up.
func eveLease() core.Lease {
	src, err := os.ReadFile("recipes/eve.lease.toml")
	check(err)
	f, err := core.ParseRecipes(src)
	check(err)
	in := core.FreezeInput{
		Name: "sandbox", PATH: "/usr/bin:/bin", Resolve: map[string]core.AbsPath{},
		Checkout: "/Users/edo/.t3/worktrees/eve/t3-ab12", Home: "/Users/edo", Layout: core.Layout{Root: "/Users/edo/.lease", SocketLimit: 100},
	}
	for _, p := range f.Programs("sandbox") {
		in.Resolve[p] = core.AbsPath("/opt/homebrew/bin/" + p)
	}
	plan, ident, err := f.Freeze(in)
	check(err)
	owner, err := core.ParseOwner("t3:thread/9f1c2d3e-4b5a-6789-abcd-ef0123456789")
	check(err)
	l := core.Lease{
		ID: "sandbox-k1z9p", Name: "sandbox", Owner: owner, Ident: ident, Key: "k1z9p", Plan: plan,
		Holds: map[core.Holder]struct{}{}, Added: map[string]core.Added{}, Runs: make([]core.StepRun, len(plan.Steps)),
		State: core.Ready{At: 1, Load: core.LoadStamp{Load1Milli: 4200, Cores: 12}},
	}
	for i, st := range plan.Steps {
		switch st := st.(type) {
		case core.Dir:
			l.Runs[i] = core.DirMade{Path: core.AbsPath("/Users/edo/.lease/k1z9p/" + st.Name), Dev: 16777230, Ino: 123456789}
		case core.Port:
			l.Runs[i] = core.PortClaimed{Port: 21412}
		case core.Job:
			l.Runs[i] = core.JobDone{InputsHash: "sha256:0123456789abcdef", Out: map[string]string{"WEB": "http://127.0.0.1:21413", "SERVER": "http://127.0.0.1:21414"}, Live: true}
		default:
			l.Runs[i] = core.ProcUp{H: core.ProcHandle{Pid: 51234, StartUs: 1764500000000000}, Since: 1}
		}
	}
	for _, name := range []string{"web", "server", "worker", "egress", "fakes"} {
		l.Added[name] = core.Added{
			Step: core.Proc{Name: name, Exe: "/opt/homebrew/bin/node", Argv: []core.Word{"/opt/homebrew/bin/node", "dist/" + core.Word(name) + ".js"}, ReadyWithin: 600, StopSignal: "TERM", Ready: core.ProbeNone{}},
			Run:  core.ProcUp{H: core.ProcHandle{Pid: 51300, StartUs: 1764500000000001}, Since: 1},
		}
	}
	return l
}

func uptime() string {
	out, err := exec.Command("uptime").Output()
	if err != nil {
		return "?"
	}
	s := strings.TrimSpace(string(out))
	if i := strings.LastIndex(s, ": "); i >= 0 {
		s = s[i+2:]
	}
	return strings.Fields(strings.ReplaceAll(s, ",", " "))[0]
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func check(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "fsyncbench: "+format+"\n", a...)
	os.Exit(2)
}
