//go:build linux

package linux

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Memory is /proc/meminfo's MemAvailable and MemTotal: "an estimate of how
// much memory is available for starting new applications, without
// swapping" (Documentation/filesystems/proc.rst).
func (p *Linux) Memory() (platform.Mem, error) {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return platform.Mem{}, err
	}
	return parseMeminfo(b)
}

func parseMeminfo(b []byte) (platform.Mem, error) {
	var m platform.Mem
	for line := range bytes.Lines(b) {
		f := strings.Fields(string(line))
		if len(f) != 3 || f[2] != "kB" {
			continue
		}
		n, err := strconv.ParseInt(f[1], 10, 64)
		if err != nil {
			return platform.Mem{}, err
		}
		switch f[0] {
		case "MemAvailable:":
			m.Avail = core.Bytes(n) << 10
		case "MemTotal:":
			m.Total = core.Bytes(n) << 10
		}
	}
	if m.Total == 0 {
		return platform.Mem{}, errors.New("/proc/meminfo: no MemTotal")
	}
	return m, nil
}
