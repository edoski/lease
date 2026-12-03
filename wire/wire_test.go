package wire

import (
	"errors"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
)

// A request with stdio attached arrives with its descriptors, and they are
// the same files: an exec's command writes where its CLI's stdout goes.
func TestDescriptorsTravelWithTheirRequest(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := net.FileConn(os.NewFile(uintptr(fds[0]), "a"))
	b, _ := net.FileConn(os.NewFile(uintptr(fds[1]), "b"))
	ca, cb := NewConn(a.(*net.UnixConn)), NewConn(b.(*net.UnixConn))
	r, w, _ := os.Pipe()
	if err := ca.Write(Request{ID: 7, Op: OpOpen, Exec: "x-abcde", Argv: []string{"/bin/true"}}, int(w.Fd()), int(w.Fd()), int(w.Fd())); err != nil {
		t.Fatal(err)
	}
	ca.Write(Request{ID: 8, Op: OpLs})
	var got Request
	if err := cb.Read(&got); err != nil || got.ID != 7 || got.Exec != "x-abcde" {
		t.Fatalf("read %+v %v", got, err)
	}
	passed, ok := cb.TakeFds(3)
	if !ok {
		t.Fatal("no descriptors came with the request")
	}
	f := os.NewFile(uintptr(passed[0]), "passed")
	f.Write([]byte("through\n"))
	f.Close()
	w.Close()
	syscall.Close(passed[1])
	syscall.Close(passed[2])
	buf := make([]byte, 16)
	n, _ := r.Read(buf)
	if string(buf[:n]) != "through\n" {
		t.Errorf("the passed descriptor wrote %q", buf[:n])
	}
	if err := cb.Read(&got); err != nil || got.ID != 8 {
		t.Errorf("the next request: %+v %v", got, err)
	}
	if _, ok := cb.TakeFds(1); ok {
		t.Error("descriptors left over")
	}
}

// A read that fails says why: a deadline is a deadline, not the peer's
// close; the peer's close is io.EOF.
func TestReadReturnsTheRealError(t *testing.T) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	fa, fb := os.NewFile(uintptr(fds[0]), "a"), os.NewFile(uintptr(fds[1]), "b")
	a, _ := net.FileConn(fa)
	b, _ := net.FileConn(fb)
	fa.Close()
	fb.Close() // the conns hold their own copies
	ca := NewConn(a.(*net.UnixConn))
	a.SetReadDeadline(time.Now().Add(-time.Second))
	var r Request
	if err := ca.Read(&r); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("a passed deadline read %v", err)
	}
	a.SetReadDeadline(time.Time{})
	b.Close()
	if err := ca.Read(&r); err != io.EOF {
		t.Errorf("the peer's close read %v", err)
	}
}
