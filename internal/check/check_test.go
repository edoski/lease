package check

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestQuantile(t *testing.T) {
	xs := []int{5, 1, 4, 2, 3}
	for q, want := range map[float64]int{0: 1, .5: 3, 1: 5} {
		if got := Quantile(xs, q); got != want {
			t.Errorf("Quantile(%v, %v) = %d, want %d", xs, q, got, want)
		}
	}
	if xs[0] != 5 {
		t.Error("Quantile sorted its input")
	}
}

func TestWaitFileWaitsForTheWholeLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "pid")
	os.WriteFile(path, []byte("12"), 0o600)
	if _, err := WaitFile(path, 20*time.Millisecond); err == nil {
		t.Fatal("a file with no newline read as written")
	}
	os.WriteFile(path, []byte("123\n"), 0o600)
	if got, err := WaitFile(path, time.Second); err != nil || got != "123" {
		t.Fatalf("WaitFile = %q %v", got, err)
	}
}

func TestLoadAvgIsANumber(t *testing.T) {
	if _, err := strconv.ParseFloat(LoadAvg(), 64); err != nil {
		t.Fatalf("LoadAvg = %q", LoadAvg())
	}
}
