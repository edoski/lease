//go:build linux

// ListenerOf on Linux, as the design specifies: each member's socket inodes from /proc/<pid>/fd, matched in /proc/net/tcp{,6}.
package main

import (
	"bufio"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

func inodesOf(pid int, into map[uint64]int) int {
	dir := "/proc/" + strconv.Itoa(pid) + "/fd"
	d, err := os.Open(dir)
	if err != nil {
		return 0
	}
	names, _ := d.Readdirnames(-1)
	d.Close()
	n := 0
	for _, name := range names {
		l, err := os.Readlink(dir + "/" + name)
		if err != nil || !strings.HasPrefix(l, "socket:[") {
			continue
		}
		ino, _ := strconv.ParseUint(l[8:len(l)-1], 10, 64)
		into[ino] = pid
		n++
	}
	return n
}

// listeners: port -> inode for every LISTEN (state 0A) row in the machine's tables
func listeners(rows *int) map[int][]uint64 {
	out := map[int][]uint64{}
	for _, f := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		sc.Scan()
		for sc.Scan() {
			*rows++
			fs := strings.Fields(sc.Text())
			if len(fs) < 10 || fs[3] != "0A" {
				continue
			}
			local := fs[1]
			port, _ := strconv.ParseUint(local[strings.LastIndexByte(local, ':')+1:], 16, 32)
			ino, _ := strconv.ParseUint(fs[9], 10, 64)
			out[int(port)] = append(out[int(port)], ino)
		}
		fh.Close()
	}
	return out
}

func checkAll(ports, members []int, rows *int, socks *int) map[int]int {
	mine := map[uint64]int{}
	for _, p := range members {
		*socks += inodesOf(p, mine)
	}
	var l map[int][]uint64
	if os.Getenv("DIAG") != "" {
		l = listenersDiag(rows)
	} else {
		l = listeners(rows)
	}
	res := map[int]int{}
	for _, port := range ports {
		for _, ino := range l[port] {
			if pid, ok := mine[ino]; ok {
				res[port] = pid
			}
		}
	}
	return res
}

func pct(d []time.Duration, q float64) float64 {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return float64(s[int(q*float64(len(s)-1))].Microseconds()) / 1000
}

func ints(s string) []int {
	var out []int
	for _, x := range strings.Split(s, ",") {
		v, _ := strconv.Atoi(x)
		out = append(out, v)
	}
	return out
}

func main() {
	members, ports, want := ints(os.Args[1]), ints(os.Args[2]), ints(os.Args[3])
	n := 1000
	durs := make([]time.Duration, 0, n)
	errs, rows, socks := 0, 0, 0
	for i := 0; i < n; i++ {
		t := time.Now()
		r := checkAll(ports, members, &rows, &socks)
		durs = append(durs, time.Since(t))
		for j, p := range ports {
			if r[p] != want[j] {
				errs++
			}
		}
	}
	fmt.Printf("members=%d ports=%d calls=%d p50=%.3fms p99=%.3fms max=%.3fms errors=%d sockets_per_call=%d table_rows_per_call=%d\n",
		len(members), len(ports), n, pct(durs, .5), pct(durs, .99), pct(durs, 1), errs, socks/n, rows/n)
}
