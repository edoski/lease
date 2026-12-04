package daemon

import (
	"net"
	"strconv"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// check answers CheckListeners (I8) on the ready get's own path: who serves
// each port, read from the members' own sockets. It first asks the members
// the last scan found, each verified still the same process, and rescans
// only when none of them holds the port. A port no member holds is matched
// against the machine's own objects' published ports (Machine.ObjectAt).
func (d *Daemon) check(e core.CheckListeners) core.Input {
	st := d.exe.State()
	out := core.Checked{ID: e.ID, Now: d.now(), Load: d.p.Load()}
	l := st.Leases[e.ID]
	if l == nil {
		return out
	}
	closure := core.NeedClosure(st, l)
	rescanned := false
	for _, port := range e.Ports {
		lst := core.Listener{Port: port}
		for pass := 0; pass < 2 && !lst.Found; pass++ {
			if pass == 1 {
				if rescanned {
					break
				}
				d.rescan(closure)
				rescanned = true
			}
			for _, c := range closure {
				if _, ok := d.p.ListenerOf(port, d.members[c.Key]); !ok { // guard:I8
					continue // none of c's members serves it
				}
				lst.Found, lst.Owner = true, core.LeaseMark{ID: c.ID}
				break
			}
		}
		if !lst.Found {
			if m, ok := d.m.ObjectAt(port); ok {
				lst.Found, lst.Owner = true, m
			}
		}
		out.Listeners = append(out.Listeners, lst)
	}
	return out
}

func (d *Daemon) rescan(ls []*core.Lease) {
	for _, l := range ls {
		if ms, err := d.p.Members(l.Key); err == nil {
			d.members[l.Key] = platform.Handles(ms)
		}
	}
}

// probeBusy reports the next candidate band ports that something outside
// lease listens on, before a request that may claim ports (§6, Ports): a
// first claim then skips a port another program took. A connection to a
// free loopback port is refused at once, so this costs about 0.1 ms a port.
func (d *Daemon) probeBusy(n int) {
	var busy []uint16
	for _, p := range core.Candidates(d.exe.State(), n) {
		c, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(int(p)), 200*time.Millisecond)
		if err == nil {
			c.Close()
			busy = append(busy, p)
		}
	}
	if len(busy) > 0 {
		d.deliver(core.Busy{Ports: busy})
	}
}
