//go:build darwin

package main

import (
	"github.com/edoski/lease/config"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/container/apple"
)

// containerKind is Apple container on the Mac, sized by [container] when a
// request names no size.
func containerKind(cfg *config.Config) container.Kind {
	_, err := lookExe("container")
	return container.Kind{Driver: apple.New(apple.Config{}), NoEngine: err != nil, Platform: "linux/arm64",
		CPUs: cfg.Container.CPUs, Memory: cfg.Container.Memory, Fallback: true}
}
