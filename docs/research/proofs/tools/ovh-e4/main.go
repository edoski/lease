// E4 rerun on OVH: one atomic file per lease (write, Sync, rename, dir Sync), timed per step.
// Rebuilt from E4-linux.md's description; the original linux-tools/e4/main.go was never committed.
package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

func pct(d []time.Duration, q float64) float64 {
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	return float64(s[int(q*float64(len(s)-1))].Microseconds()) / 1000
}

func over(d []time.Duration, lim time.Duration) int {
	n := 0
	for _, x := range d {
		if x > lim {
			n++
		}
	}
	return n
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// appendMode: the design's journal. Append 200 bytes to one open log, then Sync (E4-mac's appendbench).
func appendMode(dir string, n int) {
	f, err := os.OpenFile(filepath.Join(dir, "journal.log"), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	must(err)
	rec := make([]byte, 200)
	var syncs []time.Duration
	for i := 0; i < n; i++ {
		copy(rec, fmt.Sprintf("{\"i\":%d}", i))
		_, err := f.Write(rec)
		must(err)
		t := time.Now()
		must(f.Sync())
		syncs = append(syncs, time.Since(t))
	}
	must(f.Close())
	fmt.Printf("dir=%s n=%d\njournal_append_sync p50=%.3fms p99=%.3fms max=%.3fms over20ms=%d\n", dir, n, pct(syncs, .5), pct(syncs, .99), pct(syncs, 1), over(syncs, 20*time.Millisecond))
}

func main() {
	dir := os.Args[1]
	n := 1000
	must(os.MkdirAll(dir, 0o755))
	if len(os.Args) > 2 && os.Args[2] == "append" {
		appendMode(dir, n)
		return
	}
	tmp, target := filepath.Join(dir, "lease.json.tmp"), filepath.Join(dir, "lease.json")
	var fileSync, dirSync, whole []time.Duration
	buf := make([]byte, 1024)
	for i := 0; i < n; i++ {
		for j := range buf {
			buf[j] = byte('a' + (i+j)%26)
		}
		copy(buf, fmt.Sprintf("{\"i\":%d}", i))
		t0 := time.Now()
		f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		must(err)
		_, err = f.Write(buf)
		must(err)
		t1 := time.Now()
		must(f.Sync())
		fileSync = append(fileSync, time.Since(t1))
		must(f.Close())
		must(os.Rename(tmp, target))
		d, err := os.Open(dir)
		must(err)
		t2 := time.Now()
		must(d.Sync())
		dirSync = append(dirSync, time.Since(t2))
		must(d.Close())
		whole = append(whole, time.Since(t0))
	}
	got, err := os.ReadFile(target)
	must(err)
	row := func(name string, d []time.Duration) {
		fmt.Printf("%s p50=%.3fms p99=%.3fms max=%.3fms over20ms=%d\n", name, pct(d, .5), pct(d, .99), pct(d, 1), over(d, 20*time.Millisecond))
	}
	fmt.Printf("dir=%s n=%d\n", dir, n)
	row("file_sync", fileSync)
	row("dir_sync", dirSync)
	row("whole_replace", whole)
	fmt.Printf("last_content_on_disk=%v\n", bytes.Equal(got, buf))
}
