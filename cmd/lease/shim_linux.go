//go:build linux

package main

import "github.com/edoski/lease/platform/linux"

// shim is `lease shim`: a step's process waiting for its scope (docs/linux.md).
func shim() { linux.Shim() }
