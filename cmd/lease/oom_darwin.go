//go:build darwin

package main

// raiseOOM does nothing on macOS, which has no OOM score a process may
// set: jetsam's priorities are the kernel's and launchd's
// (docs/macos.md).
func raiseOOM(int) {}
