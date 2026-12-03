//go:build darwin

package darwin

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/edoski/lease/core"
)

// TestPeer: the handle of the process at a connection's other end is this
// process's, and a token whose pid version is another's names no process.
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
	d := newPlatform(t, core.AbsPath(t.TempDir()), nil)
	h, err := d.Peer(conn)
	me, _ := handleOf(os.Getpid())
	if err != nil || h != me {
		t.Fatalf("Peer = %+v %v, want this process, %+v", h, err, me)
	}
	tok, err := peerToken(conn)
	if err != nil {
		t.Fatal(err)
	}
	if !tokenLive(tok) {
		t.Fatal("this process's own token names no live process")
	}
	binary.LittleEndian.PutUint32(tok[7*4:], binary.LittleEndian.Uint32(tok[7*4:])+1) // val[7], the pid version
	if tokenLive(tok) {
		t.Error("a token with another pid version matched the live process")
	}
}
