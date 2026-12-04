//go:build linux

package linux

import "testing"

func TestParseMeminfo(t *testing.T) {
	b := []byte("MemTotal:       32616284 kB\nMemFree:         1234567 kB\nMemAvailable:   20123456 kB\nSwapTotal:      17825788 kB\nHugePages_Total:       0\n")
	m, err := parseMeminfo(b)
	if err != nil || m.Total != 32616284<<10 || m.Avail != 20123456<<10 {
		t.Fatalf("parseMeminfo = %+v, %v", m, err)
	}
}

// The real machine's reading: some memory available, never more than all of it.
func TestMemoryReadsTheMachine(t *testing.T) {
	m, err := (&Linux{}).Memory()
	if err != nil || m.Total <= 0 || m.Avail <= 0 || m.Avail > m.Total {
		t.Fatalf("Memory = %+v, %v", m, err)
	}
	t.Logf("MemAvailable %d MiB of %d MiB", m.Avail>>20, m.Total>>20)
}
