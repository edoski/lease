//go:build linux

package linux

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// TestPeer: the handle of the process at a connection's other end is this
// process's. It needs no user manager: Peer reads only the socket.
func TestPeer(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "s")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	client, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	conn, err := ln.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	h, err := (&Linux{}).Peer(conn)
	me, _ := HandleOf(os.Getpid())
	if err != nil || h != me {
		t.Fatalf("Peer = %+v %v, want this process, %+v", h, err, me)
	}
}
