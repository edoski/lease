//go:build darwin

package pg

// packagedBin is Homebrew's bin folder of a major.
func packagedBin(major string) string { return "/opt/homebrew/opt/postgresql@" + major + "/bin" }
