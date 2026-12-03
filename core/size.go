package core

import (
	"errors"
	"strconv"
	"strings"
)

// MiB reads a size in binary units (512M, 4G) as whole MiB: a container's
// memory, as a request and machine config's [container] give it.
func MiB(s string) (int64, error) {
	shift := map[byte]uint{'k': 10, 'm': 20, 'g': 30, 't': 40}
	digits := ""
	var unit uint
	if n := len(s); n >= 2 {
		u, ok := shift[strings.ToLower(s[n-1:])[0]]
		if ok && strings.Trim(s[:n-1], "0123456789") == "" {
			digits, unit = s[:n-1], u
		}
	}
	if digits == "" {
		return 0, errors.New("want a number and one of K, M, G, T")
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || n == 0 {
		return 0, errors.New("want a positive size")
	}
	if n > (1<<62)>>unit {
		return 0, errors.New("too large")
	}
	b := n << unit
	if b%(1<<20) != 0 {
		return 0, errors.New("not a whole number of MiB")
	}
	return b >> 20, nil
}
