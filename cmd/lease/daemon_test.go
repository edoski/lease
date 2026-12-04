package main

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/core"
	"github.com/edoski/lease/journal"
)

// A daemon that cannot start answers the client that woke it with why, and
// lease run exits at once with that line and its fix. Before, the client
// waited on a socket no one accepted while each activation failed the same
// way (4 Dec 2026). The test plays systemd and launchd: it starts an
// activation once a client waits on the socket.
func TestAStartThatFailsAnswersRunAtOnce(t *testing.T) {
	dir, err := os.MkdirTemp("", "ld") // a socket path's limit is 104 bytes on macOS
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	t.Setenv("LEASE_ROOT", dir)
	// a whole, checksummed record this release cannot decode: a newer
	// release wrote it, and the journal refuses to start without it
	data := []byte("lease-journal/2\n")
	for _, p := range []string{`{"l":{"State":{"t":"hibernating"}}}`, `{"tl":"a-aaaaa"}`} {
		data = binary.LittleEndian.AppendUint32(data, uint32(len(p)))
		data = binary.LittleEndian.AppendUint32(data, crc32.Checksum([]byte(p), crc32.MakeTable(crc32.Castagnoli)))
		data = append(data, p...)
	}
	if err := os.WriteFile(filepath.Join(dir, "journal"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: config.Socket(core.AbsPath(dir)), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	r, w, _ := os.Pipe()
	stderr := os.Stderr
	os.Stderr = w
	served := make(chan error, 1)
	go func() { // after the swap: the activation logs to the pipe too
		raw, _ := ln.SyscallConn()
		raw.Control(func(fd uintptr) { unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 10_000) })
		served <- serveActivation(ln)
	}()
	t0 := time.Now()
	exited := make(chan int, 1)
	go func() { exited <- run([]string{"--", "true"}) }()
	var code int
	select {
	case code = <-exited:
	case <-time.After(10 * time.Second):
		os.Stderr = stderr
		t.Fatal("lease run still waits 10 s after the daemon failed to start")
	}
	took := time.Since(t0)
	os.Stderr = stderr
	w.Close()
	out, _ := io.ReadAll(r)

	want := "lease: unavailable: the daemon cannot start: " + filepath.Join(dir, "journal") + ": " + journal.ErrFormat.Error() + ": the record at byte 16 does not decode"
	if code != 7 || !strings.Contains(string(out), want) || !strings.Contains(string(out), "; next: install the lease release that wrote the journal") {
		t.Errorf("lease run exited %d, printed:\n%s\nwant 7 and %q with its next", code, out, want)
	}
	if took > 3*time.Second {
		t.Errorf("lease run took %v to hear the daemon could not start", took)
	}
	select {
	case err := <-served:
		if !errors.Is(err, journal.ErrFormat) {
			t.Errorf("the activation returned %v, want the journal's error", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the failed activation did not exit")
	}
}
