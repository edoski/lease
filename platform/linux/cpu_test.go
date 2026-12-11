//go:build linux

package linux

import "testing"

func TestParseStat(t *testing.T) {
	b := []byte("cpu  100 2 30 400 5 6 7 8 9 10\ncpu0 50 1 15 200 2 3 3 4 0 0\ncpu1 50 1 15 200 3 3 4 4 0 0\nintr 1 2\nctxt 9\n")
	got, err := parseStat(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Cores != 2 || got.Busy != 100+2+30+6+7+8 || got.Idle != 400+5 {
		t.Fatalf("parseStat = %+v", got)
	}
}

func TestParseCPU(t *testing.T) {
	// fields 14 to 17 are 11, 12, 13, 14 ticks; field 22, the start, 777;
	// field 24, the resident set, 10 pages
	b := []byte("42 (a (b) c) S 1 42 42 0 -1 4194560 1 2 3 4 11 12 13 14 20 0 1 0 777 1000 10")
	ticks, startUs, rss, ok := parseCPU(b)
	if !ok || ticks != 11+12+13+14 || startUs != 777*ticksUs || rss != 10 {
		t.Fatalf("parseCPU = %d %d %d %v", ticks, startUs, rss, ok)
	}
}
