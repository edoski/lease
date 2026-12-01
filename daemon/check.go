package daemon

import (
	"net"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/edoski/lease/core"
)

// check answers CheckListeners (I8) on the ready get's own path: who serves
// each port, read from the members' own sockets. It first asks the members
// the last scan found, each verified still the same process, and rescans
// only when none of them holds the port. A port no member holds is matched
// against the daemon's own objects' published ports, cached when a start
// or stop returns, since the engine's own listing costs 21 to 103 ms
// (docs/container.md).
func (d *Daemon) check(e core.CheckListeners) core.Input {
	st := d.exe.State()
	out := core.Checked{ID: e.ID, Now: now(), Load: d.p.Load()}
	l := st.Leases[e.ID]
	if l == nil {
		return out
	}
	closure := d.closure(st, l)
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
				if _, ok := d.p.ListenerOf(port, d.members[c.Key]); ok {
					lst.Found, lst.Owner = true, core.LeaseMark{ID: c.ID}
					break
				}
			}
		}
		if !lst.Found {
			d.mu.Lock()
			m, ok := d.objPorts[port]
			d.mu.Unlock()
			if ok {
				lst.Found, lst.Owner = true, m
			}
		}
		out.Listeners = append(out.Listeners, lst)
	}
	return out
}

// closure is l and every lease it needs, at any depth.
func (d *Daemon) closure(st *core.State, l *core.Lease) []*core.Lease {
	out := []*core.Lease{l}
	for i := 0; i < len(out) && i < 64; i++ {
		x := out[i]
		holds := func(id core.LeaseID) {
			if c := st.Leases[id]; c != nil && !slices.Contains(out, c) {
				out = append(out, c)
			}
		}
		for _, run := range x.Runs {
			if h, ok := run.(core.NeedHeld); ok {
				holds(h.ID)
			}
		}
		for _, a := range x.Added {
			if h, ok := a.Run.(core.NeedHeld); ok {
				holds(h.ID)
			}
		}
	}
	return out
}

func (d *Daemon) rescan(ls []*core.Lease) {
	for _, l := range ls {
		if hs, err := d.p.Members(l.Key); err == nil {
			d.members[l.Key] = hs
		}
	}
}

// cacheObject records an object's published loopback ports as its own.
func (d *Daemon) cacheObject(m core.LeaseMark, up core.ObjectUp) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, v := range up.Out {
		if len(k) < 5 || k[:5] != "addr." {
			continue
		}
		if ap, err := netip.ParseAddrPort(v); err == nil && ap.Addr().IsLoopback() {
			d.objPorts[ap.Port()] = m
		}
	}
}

func (d *Daemon) uncacheObject(k core.Key, step string) {
	id, _ := d.idOf(k)
	d.mu.Lock()
	defer d.mu.Unlock()
	for p, m := range d.objPorts {
		if m.ID == id && m.Step == step {
			delete(d.objPorts, p)
		}
	}
}

func (d *Daemon) markOf(k core.Key, step string) core.LeaseMark {
	id, _ := d.idOf(k)
	return core.LeaseMark{ID: id, Step: step}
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
