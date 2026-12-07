// Package cmdmatch says whether a command line runs a command named by its
// words: the heavy guard's commands (lease-t3) and the placement entries of
// a lease.toml (docs/placement.md) read commands the same way.
package cmdmatch

import (
	"path"
	"strings"
)

// Match: argv's program matches pattern's first word, and pattern's other
// words follow in argv in order, with only flags and their values between
// them (`pnpm --filter web test` is `pnpm test`; `pnpm x --to test` is not).
// A word matches by glob (path.Match), whole or by its base name.
func Match(pattern, argv []string) bool {
	if len(pattern) == 0 || len(argv) == 0 || !word(pattern[0], argv[0]) {
		return false
	}
	rest := pattern[1:]
	for i := 1; i < len(argv) && len(rest) > 0; i++ {
		w := argv[i]
		switch {
		case word(rest[0], w):
			rest = rest[1:]
		case strings.HasPrefix(w, "-"):
		case strings.HasPrefix(argv[i-1], "-") && !strings.Contains(argv[i-1], "="):
			// a flag's value
		default:
			return false
		}
	}
	return len(rest) == 0
}

// Check refuses a pattern word that is not a valid glob.
func Check(pattern []string) error {
	for _, w := range pattern {
		if _, err := path.Match(w, ""); err != nil {
			return err
		}
	}
	return nil
}

func word(glob, w string) bool {
	if ok, _ := path.Match(glob, w); ok {
		return true
	}
	ok, _ := path.Match(glob, w[strings.LastIndexByte(w, '/')+1:]) // its base name; "" for "x/"
	return ok
}
