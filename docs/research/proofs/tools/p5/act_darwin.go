package main

/*
#include <launch.h>
#include <stdlib.h>
static int activate(const char *name, int *out) {
	int *fds = NULL; size_t cnt = 0;
	int err = launch_activate_socket(name, &fds, &cnt);
	if (err != 0) return -err;
	if (cnt < 1) return -1000;
	*out = fds[0]; free(fds); return 0;
}
*/
import "C"

import (
	"fmt"
	"net"
	"os"
	"unsafe"
)

func activationListener() (net.Listener, string, error) {
	name := C.CString("Listener")
	defer C.free(unsafe.Pointer(name))
	var fd C.int
	if r := C.activate(name, &fd); r != 0 {
		return nil, "", fmt.Errorf("launch_activate_socket: %d", int(r))
	}
	ln, err := net.FileListener(os.NewFile(uintptr(fd), "launchd"))
	return ln, "launchd Sockets", err
}
