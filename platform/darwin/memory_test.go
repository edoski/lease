//go:build darwin

package darwin

import "testing"

// The real machine's reading: some memory available, never more than all
// of it, in whole pages.
func TestMemoryReadsTheMachine(t *testing.T) {
	m, err := (&Darwin{}).Memory()
	if err != nil || m.Total <= 0 || m.Avail <= 0 || m.Avail > m.Total {
		t.Fatalf("Memory = %+v, %v", m, err)
	}
	t.Logf("free and file-backed: %d MiB of %d MiB (%d%%)", m.Avail>>20, m.Total>>20, m.Avail*100/m.Total)
}
