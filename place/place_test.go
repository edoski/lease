package place

import (
	"strings"
	"testing"
)

// The Mac's and OVH's own `lease ls --all` tails, as printed on 6-7 Dec 2026.
const macBusy = `quiet: 22575@1796593363560799 waiting 1h11m22s, 0 ahead, draining 7m36s, refused in 22m24s; pid 22575 (sh -c), by t3:thread/x; waits on 1 running outside it: pid 77197 (bun run)
cpu: 11.9/12 cores busy
load: 23.5/12
memory: 23.6 GiB available, floor 9.6 GiB
`
const macCalm = "cpu: 1.2/12 cores busy\nload: 2.1/12\nmemory: 34.8 GiB available, floor 9.6 GiB\n"
const ovhCalm = "cpu: 1.9/24 cores busy\nload: 2.4/24\nmemory: 24.0 GiB available, floor 3.1 GiB\n"
const ovhLow = "cpu: 3.0/24 cores busy\nload: 6.0/24\nmemory: 2.9 GiB available, floor 3.1 GiB; new work from outside running calls waits until 3.9 GiB is\n"

func tools(m Machine, kv ...string) Machine {
	for i := 0; i+1 < len(kv); i += 2 {
		m.Tools[kv[i]] = kv[i+1]
	}
	return m
}

func TestRead(t *testing.T) {
	m := Read("mac", macBusy)
	if m.Cores != 12 || m.Load1 != 23.5 || m.Busy != 11.9 || m.Avail != 23.6 || m.Low || m.Quiet != QuietDraining {
		t.Fatalf("%+v", m)
	}
	if o := Read("ovh", ovhLow); !o.Low || o.Cores != 24 {
		t.Fatalf("%+v", o)
	}
	if e := Read("x", "bash: lease: command not found\n"); e.Err == "" {
		t.Fatal("an unreadable ls must say so")
	}
	if v := Version("ffmpeg version 8.0.1-3ubuntu2 Copyright (c) 2000-2025"); v != "8.0.1" {
		t.Fatal(v)
	}
}

func TestDecide(t *testing.T) {
	suite := Job{Cores: 5.3, Tools: map[string]string{"node": "24."}}
	cases := []struct {
		name      string
		job       Job
		here, ovh Machine
		where     string
		why       string
	}{
		{"a busy Mac draining for quiet moves the suite", suite,
			tools(Read("mac", macBusy), "node", "24.19.0"), tools(Read("ovh", ovhCalm), "node", "24.22.3"), "ovh", "here would wait: it drains"},
		{"a calm Mac keeps it", suite,
			tools(Read("mac", macCalm), "node", "24.19.0"), tools(Read("ovh", ovhCalm), "node", "24.22.3"), "mac", "here has 9.9 free cores"},
		{"a declared stay never moves", Job{Stay: "uses a leased port"},
			Read("mac", macBusy), Read("ovh", ovhCalm), "mac", "stays: uses a leased port"},
		{"a tool at another version keeps it here", Job{Cores: 5, Tools: map[string]string{"ffmpeg": "9"}},
			tools(Read("mac", macBusy), "ffmpeg", "9.0.2"), tools(Read("ovh", ovhCalm), "ffmpeg", "8.0.1"), "mac", "ffmpeg 8.0.1, not 9 (here 9.0.2)"},
		{"a peer below its floor is not a place to go", suite,
			tools(Read("mac", macBusy), "node", "24.19.0"), tools(Read("ovh", ovhLow), "node", "24.22.3"), "mac", "not ovh: memory 2.9 GiB below its floor"},
		{"an unreachable peer is named", suite,
			Read("mac", macBusy), Machine{Name: "ovh", Err: "ssh: connect timed out"}, "mac", "not ovh: ssh: connect timed out"},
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
	here := Machine{Name: "mac", Cores: 12, Load1: 10, Busy: -1}
	near := Machine{Name: "ovh", Cores: 24, Load1: 21, Busy: -1}
	far := Machine{Name: "ovh", Cores: 24, Load1: 4, Busy: -1}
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
	here := tools(Read("mac", macCalm), "ffmpeg", "9.0.2")
	ovh := tools(Read("ovh", ovhCalm), "ffmpeg", "8.0.1")
	if d := Decide(Job{Want: "ovh"}, here, []Machine{ovh}); !d.Moved || d.Where != "ovh" {
		t.Fatalf("%+v", d)
	}
	if d := Decide(Job{Want: "ovh", Tools: map[string]string{"ffmpeg": "9"}}, here, []Machine{ovh}); d.Moved {
		t.Fatalf("moved to a peer with the wrong ffmpeg: %+v", d)
	}
}
