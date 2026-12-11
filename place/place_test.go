package place

import (
	"strings"
	"testing"
)

// The Mac's and OVH's readings as they were on 6-7 Dec 2026.
var (
	macDraining = State{Cores: 12, Load1: 23.5, Busy: 11.9, Avail: 23.6, Floor: 9.6, Quiet: QuietDraining}
	macBusy     = State{Cores: 12, Load1: 18.1, Busy: 11.0, Avail: 30, Floor: 9.6}
	macCalm     = State{Cores: 12, Load1: 2.1, Busy: 1.2, Avail: 34.8, Floor: 9.6}
	ovhCalm     = State{Cores: 24, Load1: 2.4, Busy: 1.9, Avail: 24, Floor: 3.1}
	ovhLow      = State{Cores: 24, Load1: 6, Busy: 3, Avail: 2.9, Floor: 3.1, Low: true}
)

func m(name string, s State, kv ...string) Machine {
	x := Machine{State: s, Name: name, Tools: map[string]string{}}
	for i := 0; i+1 < len(kv); i += 2 {
		x.Tools[kv[i]] = kv[i+1]
	}
	return x
}

func TestDecide(t *testing.T) {
	suite := Job{Cores: 6.7, Tools: map[string]string{"node": "24."}}
	cases := []struct {
		name      string
		job       Job
		here, ovh Machine
		where     string
		why       string
	}{
		{"a Mac draining for quiet moves the suite", suite,
			m("mac", macDraining, "node", "24.19.0"), m("ovh", ovhCalm, "node", "24.22.3"), "ovh", "here would wait: it drains"},
		{"a heavy suite goes to an OVH with room", suite,
			m("mac", macBusy, "node", "24.19.0"), m("ovh", ovhCalm, "node", "24.22.3"), "ovh", "heavy: its runs use 6.7 cores, and ovh has 21.6 free cores"},
		{"even from a calm Mac", suite,
			m("mac", macCalm, "node", "24.19.0"), m("ovh", ovhCalm, "node", "24.22.3"), "ovh", "heavy: its runs use 6.7 cores"},
		{"a light job on a Mac short of cores moves to a freer OVH", Job{Cores: 1.5},
			m("mac", macBusy), m("ovh", ovhCalm), "ovh", "here has no free core (6.1 over) for its 1.5"},
		{"a calm Mac keeps a light job", Job{Cores: 1.5},
			m("mac", macCalm), m("ovh", ovhCalm), "mac", "here has 9.9 free cores"},
		{"a heavy job an OVH has no room for stays on a calm Mac", suite,
			m("mac", macCalm, "node", "24.19.0"), m("ovh", State{Cores: 24, Load1: 20, Busy: 18, Avail: 20, Floor: 3.1}, "node", "24.22.3"), "mac", "here has 9.9 free cores"},
		{"a declared stay never moves", Job{Stay: "a timing run (--quiet)"},
			m("mac", macDraining), m("ovh", ovhCalm), "mac", "stays: a timing run"},
		{"a tool at another version keeps it here", Job{Cores: 5, Tools: map[string]string{"ffmpeg": "9"}},
			m("mac", macBusy, "ffmpeg", "9.0.2"), m("ovh", ovhCalm, "ffmpeg", "8.0.1"), "mac", "ffmpeg 8.0.1, not 9 (here 9.0.2)"},
		{"a missing tool keeps it here", Job{Cores: 5, Tools: map[string]string{"pdftoppm": "2"}},
			m("mac", macBusy, "pdftoppm", "25.1.0"), m("ovh", ovhCalm), "mac", "pdftoppm missing"},
		{"a peer below its floor is no place to go", suite,
			m("mac", macBusy, "node", "24.19.0"), m("ovh", ovhLow, "node", "24.22.3"), "mac", "not ovh: memory 2.9 GiB below its floor"},
		{"an unreachable peer is named", suite,
			m("mac", macBusy), Machine{Name: "ovh", Err: "unreachable: ssh: connect timed out"}, "mac", "not ovh: unreachable"},
	}
	for _, c := range cases {
		d := Decide(c.job, c.here, []Machine{c.ovh})
		if d.Where != c.where || !strings.Contains(d.Why, c.why) || d.Moved != (c.where != c.here.Name) {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

// Short of cores here, a peer only Margin freer or less keeps the job here:
// a move costs more than it gains.
func TestMarginKeepsNearEqualMachines(t *testing.T) {
	here := m("mac", State{Cores: 12, Load1: 10, Busy: -1})
	near := m("ovh", State{Cores: 24, Load1: 21, Busy: -1})
	far := m("ovh", State{Cores: 24, Load1: 4, Busy: -1})
	if d := Decide(Job{Cores: 5}, here, []Machine{near}); d.Moved {
		t.Fatalf("moved for one core: %+v", d)
	}
	if d := Decide(Job{Cores: 5}, here, []Machine{far}); !d.Moved {
		t.Fatalf("kept on a short machine beside a free one: %+v", d)
	}
}

// A peer named with --place takes the job when it fits, whatever the load,
// and never when it does not.
func TestWantedPeer(t *testing.T) {
	here := m("mac", macCalm, "ffmpeg", "9.0.2")
	ovh := m("ovh", ovhCalm, "ffmpeg", "8.0.1")
	if d := Decide(Job{Want: "ovh"}, here, []Machine{ovh}); !d.Moved || d.Where != "ovh" {
		t.Fatalf("%+v", d)
	}
	if d := Decide(Job{Want: "ovh", Tools: map[string]string{"ffmpeg": "9"}}, here, []Machine{ovh}); d.Moved {
		t.Fatalf("moved to a peer with the wrong ffmpeg: %+v", d)
	}
}

// With Seen runs near the load on both machines, their history decides,
// heavy or not, not free cores: the measured suite runs 86 s on a calm Mac
// and 135 s on OVH, so a calm Mac keeps it even when OVH has more free
// cores, and a Mac at load 1.5 per core, where it ran 200 s, gives it to
// OVH. Without that history a heavy job goes to a peer with room.
func TestHistoryDecides(t *testing.T) {
	runs := func(load float64, ran ...float64) []Run {
		var rs []Run
		for _, r := range ran {
			rs = append(rs, Run{Ran: r, Load: load})
		}
		return rs
	}
	mac := m("mac", State{Cores: 12, Load1: 2.4, Busy: -1})
	mac.Runs = append(runs(0.2, 84, 86, 90), runs(1.5, 190, 200, 210)...)
	ovh := m("ovh", State{Cores: 24, Load1: 2.4, Busy: -1})
	ovh.Runs = runs(0.1, 135, 137, 142)
	if d := Decide(Job{Cores: 9}, mac, []Machine{ovh}); d.Moved || !strings.Contains(d.Why, "predict 86s here") {
		t.Fatalf("a calm Mac gave the suite away: %+v", d)
	}
	mac.Load1 = 18
	if d := Decide(Job{Cores: 9}, mac, []Machine{ovh}); !d.Moved || !strings.Contains(d.Why, "200s here") {
		t.Fatalf("a loaded Mac kept the suite: %+v", d)
	}
	if d := Decide(Job{Cores: 9}, m("mac", State{Cores: 12, Load1: 2.4, Busy: -1}), []Machine{ovh}); !d.Moved || !strings.Contains(d.Why, "heavy") {
		t.Fatalf("a heavy job with no history here stayed beside a peer with room: %+v", d)
	}
	ovh.Runs = ovh.Runs[:2] // too few on OVH: free cores decide
	if d := Decide(Job{Cores: 1.5}, mac, []Machine{ovh}); !d.Moved || !strings.Contains(d.Why, "free cores") {
		t.Fatalf("%+v", d)
	}
}

func TestVersion(t *testing.T) {
	for in, want := range map[string]string{"ffmpeg version 8.0.1-3ubuntu2 Copyright (c) 2000-2025": "8.0.1", "v24.19.0": "24.19.0", "11.10.0": "11.10.0", "": ""} {
		if got := Version(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}
