package darwin

import (
	"encoding/binary"
	"strings"
	"testing"
)

func record(argc int, strs ...string) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(argc))
	return append(b, strings.Join(strs, "\x00")+"\x00"...)
}

func TestParseArgs(t *testing.T) {
	for name, c := range map[string]struct {
		rec  []byte
		want args
	}{
		"readable": {record(3, "/usr/bin/node", "\x00\x00node", "a.js", "", "HOME=/h", "TMPDIR=/l/aaaaa/tmp/web/", "TMPDIR=/second"),
			args{exe: "/usr/bin/node", env: true, tmpdir: "/l/aaaaa/tmp/web/"}},
		"an empty argument is no end": {record(4, "/usr/bin/node", "node", "", "x", "", "TMPDIR=/t/"),
			args{exe: "/usr/bin/node", env: true, tmpdir: "/t/"}},
		"env without TMPDIR": {record(1, "/usr/bin/env", "env", "FOO=1"),
			args{exe: "/usr/bin/env", env: true}},
		"an Apple binary: nothing after argv": {record(2, "/bin/sleep", "\x00\x00\x00\x00/bin/sleep", "30", ""),
			args{exe: "/bin/sleep"}},
		"cut short in argv": {record(5, "/bin/sh", "sh", "-c"),
			args{exe: "/bin/sh"}},
	} {
		got, ok := parseArgs(c.rec)
		if !ok || got != c.want {
			t.Errorf("%s: %+v %v, want %+v", name, got, ok, c.want)
		}
	}
	if _, ok := parseArgs([]byte{1, 0}); ok {
		t.Error("a short record parsed")
	}
}
