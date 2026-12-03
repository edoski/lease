//go:build linux

package pg

// packagedBin is PGDG's bin folder of a major.
func packagedBin(major string) string { return "/usr/lib/postgresql/" + major + "/bin" }
