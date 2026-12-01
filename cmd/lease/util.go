package main

import (
	"os/exec"
	"strings"
)

func lookExe(name string) (string, error) { return exec.LookPath(name) }

func output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}
