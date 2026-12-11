package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A lease folder no lease has goes at the daemon's next start when it holds
// no file, only folders; one holding any file stays for lease doctor.
func TestAStartRemovesAStrayFolderThatHoldsNoFile(t *testing.T) {
	r := newRig(t)
	r.close()
	empty := filepath.Join(string(r.root), "zzzz2")
	full := filepath.Join(string(r.root), "zzzz3")
	for _, d := range []string{filepath.Join(empty, "home/app/x"), filepath.Join(full, "home")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(full, "home/notes"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.start()
	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Errorf("the stray folder that holds no file is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(full, "home/notes")); err != nil {
		t.Errorf("the stray folder holding a file was touched: %v", err)
	}
	if log := r.log.String(); !strings.Contains(log, "removed 1 stray folders that held no file: [zzzz2]") || !strings.Contains(log, "1 stray folders for lease doctor: [zzzz3]") {
		t.Errorf("the log names neither:\n%s", log)
	}
	r.close()
}
