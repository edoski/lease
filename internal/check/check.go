// Package check is what the repository's proof tools and real-OS suites
// share: dying on an error, waiting for a helper's file, the load average
// a timing ran under, and a quantile of its samples.
package check

import (
	"cmp"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Fatal prints "<tool>: <line>" on stderr, the tool being this program,
// and exits 2.
func Fatal(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s: %s\n", filepath.Base(os.Args[0]), fmt.Sprintf(format, a...))
	os.Exit(2)
}

// Must is Fatal on a non-nil err.
func Must(err error) {
	if err != nil {
		Fatal("%v", err)
	}
}

// WaitFile is a file's content, trimmed, once a helper has written it
// whole: it ends in a newline. It waits at most d.
func WaitFile(path string, d time.Duration) (string, error) {
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(b), "\n") {
			return strings.TrimSpace(string(b)), nil
		}
	}
	return "", fmt.Errorf("%s never written", path)
}

// LoadAvg is the machine's 1-minute load average, as its OS prints it, or
// "unread".
func LoadAvg() string {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		b, err = exec.Command("sysctl", "-n", "vm.loadavg").Output() // macOS: "{ 1.23 1.45 1.67 }"
	}
	if f := strings.Fields(strings.Trim(strings.TrimSpace(string(b)), "{}")); err == nil && len(f) > 0 {
		return f[0]
	}
	return "unread"
}

// Quantile is the q-quantile of xs (0 ≤ q ≤ 1), by nearest rank over a
// sorted copy; Quantile(xs, 1) is the largest.
func Quantile[T cmp.Ordered](xs []T, q float64) T {
	s := slices.Clone(xs)
	slices.Sort(s)
	return s[int(q*float64(len(s)-1))]
}
