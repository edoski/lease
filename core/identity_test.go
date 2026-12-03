package core

import "testing"

func TestIdentitiesRoundTrip(t *testing.T) {
	n := 0
	k := NewKey(func(int) int { n++; return n % 32 }, func(k Key) bool { return k == "bcdef" })
	if k != "ghijk" {
		t.Errorf("NewKey skipped to %q, want the next draw past the taken bcdef", k)
	}
	if got, ok := ParseKey(string(k)); !ok || got != k {
		t.Errorf("ParseKey(%q) = %q %v", k, got, ok)
	}
	for _, bad := range []string{"", "abcd", "abcdef", "ABCDE", "abcd1", "stra/"} {
		if _, ok := ParseKey(bad); ok {
			t.Errorf("ParseKey(%q) took it", bad)
		}
	}
	h := ProcHandle{Pid: 123, StartUs: 456}
	if c := CallIDOf(h); c != "123@456" {
		t.Errorf("CallIDOf = %q", c)
	} else if got, ok := c.Handle(); !ok || got != h {
		t.Errorf("Handle = %v %v", got, ok)
	}
	for _, bad := range []CallID{"", "123", "0@5", "x@5", "5@x"} {
		if _, ok := bad.Handle(); ok {
			t.Errorf("%q.Handle() took it", bad)
		}
	}
	if s := ExecStep("123@456"); s != "exec-123@456" {
		t.Errorf("ExecStep = %q", s)
	} else if c, ok := ExecCall(s); !ok || c != "123@456" {
		t.Errorf("ExecCall = %q %v", c, ok)
	}
	if _, ok := ExecCall("web"); ok {
		t.Error("ExecCall read a call from a plain step")
	}
}
