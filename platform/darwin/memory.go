//go:build darwin

package darwin

import (
	"golang.org/x/sys/unix"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// Memory is free plus file-backed pages: what the kernel can hand to new
// work without compressing or swapping anything, as Linux's MemAvailable
// is. XNU counts exactly these as available for jetsam
// (VM_CHECK_MEMORYSTATUS in osfmk/vm/vm_page.h: vm_page_pageable_external_count
// + vm_page_free_count). kern.memorystatus_level, what memory_pressure
// prints as "free percentage", is not it on macOS: it also counts active and
// inactive anonymous pages, which are in use and leave only through the
// compressor (measured 4 Dec on a 96 GiB Mac: 76% there, 29% by this).
func (d *Darwin) Memory() (platform.Mem, error) {
	free, err := unix.SysctlUint32("vm.page_free_count")
	if err != nil {
		return platform.Mem{}, err
	}
	file, err := unix.SysctlUint32("vm.page_pageable_external_count")
	if err != nil {
		return platform.Mem{}, err
	}
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return platform.Mem{}, err
	}
	page := core.Bytes(unix.Getpagesize())
	return platform.Mem{Avail: (core.Bytes(free) + core.Bytes(file)) * page, Total: core.Bytes(total)}, nil
}
