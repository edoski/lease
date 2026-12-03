//go:build darwin

package main

/*
#include <libproc.h>
#include <sys/proc_info.h>
#include <stdlib.h>
#include <arpa/inet.h>

// listening TCP ports of one pid, written into out (up to max); returns count, or -1 if the pid is gone
static int listeners(int pid, int *out, int max, int *nsock) {
	int sz = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, NULL, 0);
	if (sz <= 0) return -1;
	struct proc_fdinfo *fds = malloc(sz + 64*sizeof(struct proc_fdinfo));
	sz = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds, sz + 64*sizeof(struct proc_fdinfo));
	if (sz <= 0) { free(fds); return -1; }
	int n = sz / sizeof(struct proc_fdinfo), c = 0;
	*nsock = 0;
	for (int i = 0; i < n; i++) {
		if (fds[i].proc_fdtype != PROX_FDTYPE_SOCKET) continue;
		(*nsock)++;
		struct socket_fdinfo si;
		if (proc_pidfdinfo(pid, fds[i].proc_fd, PROC_PIDFDSOCKETINFO, &si, sizeof(si)) != sizeof(si)) continue;
		if (si.psi.soi_kind != SOCKINFO_TCP) continue;
		if (si.psi.soi_proto.pri_tcp.tcpsi_state != TSI_S_LISTEN) continue;
		if (c < max) out[c++] = ntohs(si.psi.soi_proto.pri_tcp.tcpsi_ini.insi_lport);
	}
	free(fds);
	return c;
}
*/
import "C"

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

var socks int

func portsOf(pid int) []int {
	var buf [64]C.int
	var ns C.int
	n := int(C.listeners(C.int(pid), &buf[0], 64, &ns))
	socks += int(ns)
	if n < 0 {
		return nil
	}
	out := make([]int, n)
	for i := 0; i < n; i++ {
		out[i] = int(buf[i])
	}
	return out
}

// ListenerOf: the member listening on port, scanning only the given members, stopping at the first hit
func ListenerOf(port int, among []int) (int, bool) {
	for _, pid := range among {
		for _, p := range portsOf(pid) {
			if p == port {
				return pid, true
			}
		}
	}
	return 0, false
}

// CheckAll: one pass over every member, then every exported port looked up (the I8 check at a ready get)
func CheckAll(ports []int, among []int) map[int]int {
	owner := map[int]int{}
	for _, pid := range among {
		for _, p := range portsOf(pid) {
			if _, ok := owner[p]; !ok {
				owner[p] = pid
			}
		}
	}
	res := map[int]int{}
	for _, p := range ports {
		res[p] = owner[p]
	}
	return res
}

func pct(d []time.Duration, q float64) float64 {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	i := int(q * float64(len(s)-1))
	return float64(s[i].Microseconds()) / 1000
}

func main() {
	var m struct {
		Members []int `json:"members"`
	}
	b, _ := os.ReadFile(os.Args[1])
	json.Unmarshal(b, &m)
	var ports []int
	for _, s := range strings.Split(os.Args[2], ",") {
		p, _ := strconv.Atoi(s)
		ports = append(ports, p)
	}
	want := map[int]int{} // port -> expected pid, from eve's own status
	for _, kv := range strings.Split(os.Args[3], ",") {
		x := strings.Split(kv, ":")
		p, _ := strconv.Atoi(x[0])
		q, _ := strconv.Atoi(x[1])
		want[p] = q
	}
	n := 1000
	mode := os.Args[4]
	errs := 0
	durs := make([]time.Duration, 0, n)
	socks = 0
	for i := 0; i < n; i++ {
		t := time.Now()
		switch mode {
		case "all":
			r := CheckAll(ports, m.Members)
			durs = append(durs, time.Since(t))
			for p, pid := range want {
				if r[p] != pid {
					errs++
				}
			}
		case "worst": // a port no member listens on: every member scanned
			_, ok := ListenerOf(1, m.Members)
			durs = append(durs, time.Since(t))
			if ok {
				errs++
			}
		case "one": // each exported port in turn, first-hit
			p := ports[i%len(ports)]
			pid, ok := ListenerOf(p, m.Members)
			durs = append(durs, time.Since(t))
			if !ok || (want[p] != 0 && pid != want[p]) {
				errs++
			}
		}
	}
	fmt.Printf("mode=%s members=%d ports=%d calls=%d p50=%.3fms p99=%.3fms max=%.3fms errors=%d sockets_per_call=%d\n",
		mode, len(m.Members), len(ports), n, pct(durs, .5), pct(durs, .99), pct(durs, 1), errs, socks/n)
}
