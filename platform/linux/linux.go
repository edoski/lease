//go:build linux

// Package linux is §6's platform on Linux with a systemd user manager: each
// step runs in its own scope, lease-<key>-<step>.scope, in the lease's
// slice, lease-<key>.slice, a child of lease.slice by name.
package linux

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Config is what the daemon knows at start, from machine config.
type Config struct {
	Root    core.AbsPath   // lease's root; default $HOME/.lease
	Prefix  string         // unit names; default "lease": lease.slice, lease-<key>.slice
	DropEnv []string       // [spawn] drop_env
	Skip    []core.AbsPath // [members] skip: no member, nor its descendants
	// OOMScoreAdj is the oom_score_adj every spawned process gets, at
	// least, before its first instruction ([memory] oom_score_adj); 0
	// leaves what it inherits.
	OOMScoreAdj int
	// IDOf names the lease a key belongs to; MemberOf answers only for
	// known keys. The daemon reads it from its state, then plan.json.
	IDOf func(core.Key) (core.LeaseID, bool)
}

// Linux is the backend. It is safe for concurrent use.
type Linux struct {
	cfg   Config
	shim  string // this executable, which runs Shim when argv[1] is "shim"
	sd    *manager
	mgrCg string // the user manager's cgroup, e.g. /user.slice/user-1001.slice/user@1001.service
	base  string // /sys/fs/cgroup + mgrCg + /<prefix>.slice

	skip map[string]bool // [members] skip, as /proc/<pid>/exe names each

	mu     sync.Mutex
	stamps map[int]platform.Member // what a spawn or the closure found, until the process exits
	exits  map[int]*exitBox        // the processes this daemon spawned, by pid
}

var _ platform.Platform = (*Linux)(nil)

func New(cfg Config) (*Linux, error) {
	if cfg.Root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		cfg.Root = core.AbsPath(filepath.Join(home, ".lease"))
	}
	if cfg.Prefix == "" {
		cfg.Prefix = "lease"
	}
	shim, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if cfg.IDOf == nil {
		return nil, errors.New("linux platform: IDOf is required")
	}
	mgr := userManagerCgroup(readCgroup(os.Getpid()))
	if mgr == "" {
		return nil, errors.New("linux platform: not under a systemd user manager")
	}
	sd, err := dialManager()
	if err != nil {
		return nil, err
	}
	return &Linux{
		cfg: cfg, shim: shim, sd: sd, mgrCg: mgr, base: "/sys/fs/cgroup" + mgr + "/" + cfg.Prefix + ".slice",
		skip: platform.SkipSet(cfg.Skip), stamps: map[int]platform.Member{}, exits: map[int]*exitBox{},
	}, nil
}

// userManagerCgroup cuts a cgroup path after its user@<uid>.service.
func userManagerCgroup(cg string) string {
	parts := strings.Split(cg, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, "user@") && strings.HasSuffix(p, ".service") {
			return strings.Join(parts[:i+1], "/")
		}
	}
	return ""
}

func (p *Linux) Close() error { return p.sd.conn.Close() }

func (p *Linux) sliceName(k core.Key) string { return p.cfg.Prefix + "-" + string(k) + ".slice" }
func (p *Linux) sliceDir(k core.Key) string  { return p.base + "/" + p.sliceName(k) }
func (p *Linux) scopeName(k core.Key, step string) string {
	return p.cfg.Prefix + "-" + string(k) + "-" + escape(step) + ".scope"
}

// unitOf reads a cgroup path: the lease and step whose scope holds it.
func (p *Linux) unitOf(cg string) (core.Key, string, string, bool) {
	rest, ok := strings.CutPrefix(cg, p.mgrCg+"/"+p.cfg.Prefix+".slice/"+p.cfg.Prefix+"-")
	if !ok || len(rest) < 5 {
		return "", "", "", false
	}
	k := core.Key(rest[:5])
	rest, ok = strings.CutPrefix(rest[5:], ".slice/"+p.cfg.Prefix+"-"+string(k)+"-")
	if !ok {
		return "", "", "", false
	}
	scope, _, _ := strings.Cut(rest, "/")
	esc, ok := strings.CutSuffix(scope, ".scope")
	if !ok {
		return "", "", "", false
	}
	return k, unescape(esc), p.cfg.Prefix + "-" + string(k) + "-" + scope, true
}

func (p *Linux) Layout() core.Layout { return core.Layout{Root: p.cfg.Root, SocketLimit: 100} }

func (p *Linux) Load() core.LoadStamp {
	b, _ := os.ReadFile("/proc/loadavg")
	f := strings.Fields(string(b))
	l := 0.0
	if len(f) > 0 {
		l, _ = strconv.ParseFloat(f[0], 64)
	}
	return core.LoadStamp{Load1Milli: int(l*1000 + 0.5), Cores: runtime.NumCPU()}
}
