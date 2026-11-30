package main

import (
	"fmt"
	"net"
	"os"
	"strconv"
)

func activationListener() (net.Listener, string, error) {
	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) || os.Getenv("LISTEN_FDS") != "1" {
		return nil, "", fmt.Errorf("LISTEN_PID=%s LISTEN_FDS=%s", os.Getenv("LISTEN_PID"), os.Getenv("LISTEN_FDS"))
	}
	ln, err := net.FileListener(os.NewFile(3, "systemd"))
	return ln, "systemd socket", err
}
