package core

import "testing"

func TestMiB(t *testing.T) {
	for in, want := range map[string]int64{"512M": 512, "512m": 512, "4G": 4096, "1T": 1 << 20, "2048K": 2} {
		if got, err := MiB(in); err != nil || got != want {
			t.Errorf("MiB(%s) = %d %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "G", "4", "1.5G", "-4G", "4GB", "0M", "100K", "99999999999999T"} {
		if got, err := MiB(in); err == nil {
			t.Errorf("MiB(%s) = %d, want an error", in, got)
		}
	}
}
