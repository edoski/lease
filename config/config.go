// Package config is lease's machine config, <root>/config.toml, and the
// root itself: ~/.lease, or $LEASE_ROOT for a test install. The daemon
// reads it once per activation; the CLI reads [owner] from.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/edoski/lease/core"
)

// Config is the machine config (docs/design.md §2.3, §5.1, §5.3, §6).
type Config struct {
	Owner struct {
		// From lists owner templates; the first whose variables are all set
		// and non-empty wins (§2.3).
		From []string `toml:"from"`
		// Sources are owner sources, each an absolute path to a program
		// speaking lease-owner/1 on its stdio (§5.3).
		Sources []string `toml:"sources"`
		// Acting lists the schemes whose answers decide grades. A source's
		// scheme not listed runs in shadow mode: its answers are journaled
		// in <root>/shadow.jsonl and the core reads its owners as unknown.
		Acting []string `toml:"acting"`
	} `toml:"owner"`
	Spawn struct {
		DropEnv []string `toml:"drop_env"`
	} `toml:"spawn"`
	Members struct {
		Skip []string `toml:"skip"`
	} `toml:"members"`
	// PG maps a major to its packaged bin folder: [pg.bin] 17 = "…".
	PG struct {
		Bin map[string]string `toml:"bin"`
	} `toml:"pg"`
	Container struct {
		CPUs   int    `toml:"cpus"`
		Memory string `toml:"memory"`
	} `toml:"container"`
	Linux struct {
		SliceWeight int `toml:"slice_weight"`
	} `toml:"linux"`
	Memory struct {
		// Floor is the available memory below which new work from outside
		// every running call's tree waits (§4.4, I21): a percentage of the
		// machine's memory ("10%"), a size ("4G"), or "0" for none. ""
		// is DefaultFloor.
		Floor string `toml:"floor"`
		// OOMScoreAdj is the oom_score_adj, at least, of everything lease
		// starts on Linux: leased processes, exec's and run's commands and
		// lease's containers; 1 to 1000, never lowering a score. 0 is
		// DefaultOOMScoreAdj.
		OOMScoreAdj int `toml:"oom_score_adj"`
	} `toml:"memory"`
	Place struct {
		// Peers are the ssh hosts a run declared in a lease.toml's [place]
		// may move to (docs/placement.md). None: every run stays here.
		Peers []string `toml:"peers"`
		// Lease is the lease CLI on the peers, relative to their home
		// unless absolute. "" is DefaultPeerLease.
		Lease string `toml:"lease"`
		// Path is folders put before PATH for runs placed on this machine,
		// and for the tool versions it reports to their callers: a tool at
		// the version the other machine has, kept for placed runs only.
		Path []string `toml:"path"`
		// Run is this machine's own place entries, [place.run.<name>], as a
		// lease.toml's [place.<name>]: for a command of a checkout whose
		// lease.toml declares none, and only once work.json records it
		// using place.Heavy cores or more (docs/placement.md).
		Run map[string]core.PlaceDecl `toml:"run"`
	} `toml:"place"`
	// PlaceRuns is Place.Run, checked, as Load reads it.
	PlaceRuns []core.PlaceEntry `toml:"-"`
	Workspace struct {
		// Root is where `lease get workspace` makes checkouts, absolute.
		// "" is <root>/workspaces.noindex (docs/workspace.md).
		Root string `toml:"root"`
	} `toml:"workspace"`
	Spotlight struct {
		// Check lists folders lease doctor warns about when macOS Spotlight
		// indexes files changed in them in the last day, beside lease's
		// root and the workspace root, which it always checks. A leading ~
		// is the home folder.
		Check []string `toml:"check"`
	} `toml:"spotlight"`
	// Slots is how many runs hold each named slot at once (§4.4, I23):
	// [slots] heavy-proof = 2. A slot it does not name holds one.
	Slots map[string]int `toml:"slots"`
}

// SlotSize is how many runs hold the slot name at once: its [slots]
// entry, 1 when it has none.
func (c *Config) SlotSize(name string) int {
	if n := c.Slots[name]; n > 0 {
		return n
	}
	return 1
}

// DefaultPeerLease is where lease setup links the CLI on every machine.
const DefaultPeerLease = ".local/bin/lease"

// DefaultFloor is [memory] floor when the config names none: 10% of the
// machine's memory, the available memory below which earlyoom, a standard
// userspace OOM preventer, judges a Linux machine out of memory (its -m
// default, measured against MemAvailable). Agents alone leave both agent
// machines measured far above it (docs/design.md §4.4), so it holds nothing
// back on a machine that is not filling.
const DefaultFloor = "10%"

// DefaultOOMScoreAdj is [memory] oom_score_adj when the config names none:
// the kernel's largest, an absolute value, so lease's work is killed
// before any agent whatever score the agent's tree inherited (docs/linux.md).
const DefaultOOMScoreAdj = 1000

// DefaultFrom is [owner] from when the config names none.
var DefaultFrom = []string{"$LEASE_OWNER"}

// Root is lease's root: $LEASE_ROOT if set, else ~/.lease.
func Root() (core.AbsPath, error) {
	if r := os.Getenv("LEASE_ROOT"); r != "" {
		if !filepath.IsAbs(r) {
			return "", fmt.Errorf("LEASE_ROOT %q is not absolute", r)
		}
		return core.AbsPath(filepath.Clean(r)), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return core.AbsPath(filepath.Join(home, ".lease")), nil
}

// Path is the config file under root.
func Path(root core.AbsPath) string { return filepath.Join(string(root), "config.toml") }

// Socket is the daemon's socket under root (§5.4).
func Socket(root core.AbsPath) string { return filepath.Join(string(root), "d.sock") }

// Load reads root's config; a missing file is the empty config.
func Load(root core.AbsPath) (*Config, error) {
	b, err := os.ReadFile(Path(root))
	if errors.Is(err, os.ErrNotExist) {
		c := &Config{}
		c.Owner.From = DefaultFrom
		return c, nil
	}
	if err != nil {
		return nil, err
	}
	c, err := parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", Path(root), err)
	}
	return c, nil
}

// parse reads a config's text and checks it as Load does: no unknown key,
// absolute paths, sizes as the code that uses them reads them.
func parse(b []byte) (*Config, error) {
	c := &Config{}
	md, err := toml.Decode(string(b), c)
	if err != nil {
		return nil, err
	}
	if un := md.Undecoded(); len(un) > 0 {
		return nil, fmt.Errorf("unknown key %s", un[0])
	}
	if c.Owner.From == nil {
		c.Owner.From = DefaultFrom
	}
	for _, p := range append(slices.Clone(c.Owner.Sources), c.Members.Skip...) {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("%q is not an absolute path", p)
		}
	}
	for _, p := range c.Place.Path {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("[place] path %q is not absolute", p)
		}
	}
	for _, p := range c.Place.Peers {
		if p == "" || strings.HasPrefix(p, "-") || strings.ContainsAny(p, " \t\n/") {
			return nil, fmt.Errorf("[place] peers: %q is not an ssh host", p)
		}
	}
	if c.Place.Lease == "" {
		c.Place.Lease = DefaultPeerLease
	}
	runs, err := core.ParsePlaces(c.Place.Run)
	if err != nil {
		return nil, fmt.Errorf("[place.run]: %v", err)
	}
	c.PlaceRuns = runs
	if r := c.Workspace.Root; r != "" && !filepath.IsAbs(r) {
		return nil, fmt.Errorf("[workspace] root %q is not absolute", r)
	}
	for _, p := range c.Spotlight.Check {
		if !filepath.IsAbs(p) && p != "~" && !strings.HasPrefix(p, "~/") {
			return nil, fmt.Errorf("[spotlight] check %q is not absolute", p)
		}
	}
	for name, n := range c.Slots {
		if rf := core.CheckSlot(name, false, false); rf != nil {
			return nil, fmt.Errorf("[slots] %q is not a slot name: 1 to %d bytes of a-z, 0-9, '-', '.' and '_', starting with a letter or a digit", name, core.MaxSlotName)
		}
		if n < 1 {
			return nil, fmt.Errorf("[slots] %s = %d: a slot holds at least one run", name, n)
		}
	}
	for m, b := range c.PG.Bin {
		if !filepath.IsAbs(b) {
			return nil, fmt.Errorf("[pg.bin] %s = %q is not absolute", m, b)
		}
	}
	if err := c.checkSizes(); err != nil {
		return nil, err
	}
	return c, nil
}

// MaxSliceWeight is systemd's largest CPUWeight; its smallest is 1.
const MaxSliceWeight = 10000

// checkSizes reads the sizes as the code that uses them does: [container]
// memory as a container's memory (core.MiB), cpus from 1 to this machine's,
// [linux] slice_weight in systemd's CPUWeight range. 0 and "" are unset.
func (c *Config) checkSizes() error {
	if m := c.Container.Memory; m != "" {
		if _, err := core.MiB(m); err != nil {
			return fmt.Errorf("[container] memory = %q: %v", m, err)
		}
	}
	if n := c.Container.CPUs; n < 0 || n > runtime.NumCPU() {
		return fmt.Errorf("[container] cpus = %d: want 1 to this machine's %d", n, runtime.NumCPU())
	}
	if w := c.Linux.SliceWeight; w < 0 || w > MaxSliceWeight {
		return fmt.Errorf("[linux] slice_weight = %d: want 1 to %d", w, MaxSliceWeight)
	}
	if _, err := c.Floor(1 << 30); err != nil {
		return err
	}
	if a := c.Memory.OOMScoreAdj; a < 0 || a > 1000 {
		return fmt.Errorf("[memory] oom_score_adj = %d: want 1 to 1000, above the agents'; it only ever raises a score", a)
	}
	return nil
}

// Floor is [memory] floor in bytes on a machine with total bytes of memory.
func (c *Config) Floor(total core.Bytes) (core.Bytes, error) {
	f := c.Memory.Floor
	if f == "" {
		f = DefaultFloor
	}
	if f == "0" {
		return 0, nil
	}
	if pct, ok := strings.CutSuffix(f, "%"); ok {
		n, err := strconv.Atoi(pct)
		if err != nil || n < 0 || n > 90 {
			return 0, fmt.Errorf("[memory] floor = %q: want a whole percentage from 0%% to 90%%, a size such as 4G, or 0", f)
		}
		return total / 100 * core.Bytes(n), nil
	}
	mib, err := core.MiB(f)
	if err != nil {
		return 0, fmt.Errorf("[memory] floor = %q: %v", f, err)
	}
	return core.Bytes(mib) << 20, nil
}

// OOMScore is [memory] oom_score_adj, or its default.
func (c *Config) OOMScore() int {
	if c.Memory.OOMScoreAdj == 0 {
		return DefaultOOMScoreAdj
	}
	return c.Memory.OOMScoreAdj
}

// Skip is [members] skip as the platforms take it.
func (c *Config) Skip() []core.AbsPath {
	out := make([]core.AbsPath, len(c.Members.Skip))
	for i, s := range c.Members.Skip {
		out[i] = core.AbsPath(s)
	}
	return out
}

// Acts reports whether scheme's answers decide grades.
func (c *Config) Acts(scheme string) bool { return slices.Contains(c.Owner.Acting, scheme) }

// OwnerFrom expands [owner] from against lookup: the first template whose
// variables are all set and non-empty, or "" when none is.
func OwnerFrom(from []string, lookup func(string) (string, bool)) string {
	for _, t := range from {
		ok := true
		out := os.Expand(t, func(k string) string {
			v, set := lookup(k)
			if !set || v == "" {
				ok = false
			}
			return v
		})
		if ok && strings.TrimSpace(out) != "" {
			return out
		}
	}
	return ""
}

// NoOwner is the cause of a refusal for want of an owner: the variables
// [owner] from reads, none of whose templates is complete.
func (c *Config) NoOwner() string {
	var vars []string
	for _, t := range c.Owner.From {
		os.Expand(t, func(k string) string {
			if !slices.Contains(vars, k) {
				vars = append(vars, k)
			}
			return ""
		})
	}
	switch len(vars) {
	case 0:
		return "no owner ([owner] from is empty)"
	case 1:
		return "no owner (" + vars[0] + " is unset)"
	}
	return "no owner (" + strings.Join(vars[:len(vars)-1], ", ") + " and " + vars[len(vars)-1] + " are unset)"
}
