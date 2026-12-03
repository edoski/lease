//go:build !linux

package conformance

import "errors"

// hideEnv: only Linux lets a process hide its own environment; macOS
// hides Apple binaries' (Harness.Hidden).
func hideEnv() error { return errors.New("no way to hide an environment here") }
