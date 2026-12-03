//go:build linux

package main

import (
	"runtime"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/container/docker"
)

// containerKind is native Docker on Linux.
func containerKind(*config.Config) container.Kind {
	_, err := lookExe("docker")
	return container.Kind{Driver: docker.New(docker.Config{}), NoEngine: err != nil, Platform: "linux/" + runtime.GOARCH}
}
