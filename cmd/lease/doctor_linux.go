//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
)

// activation: <name>.socket enabled, and lingering on so it survives logout.
func activation(_ core.AbsPath, label string) []finding {
	unit := label + ".socket"
	var out []finding
	if s, _ := output("systemctl", "--user", "is-enabled", unit); s != "enabled" {
		out = append(out, fix("systemd "+unit, "is-enabled says "+strconv.Quote(s), "lease setup --label "+label))
	} else {
		out = append(out, ok("systemd "+unit+" enabled"))
	}
	user := os.Getenv("USER")
	if user == "" {
		user, _ = output("id", "-un")
	}
	if _, err := os.Stat("/var/lib/systemd/linger/" + user); err != nil {
		out = append(out, fix("lingering", "off for "+user, "loginctl enable-linger "+user))
	} else {
		out = append(out, ok("lingering on for "+user))
	}
	return out
}

// engine: the machine's dockerd answers.
func engine() []finding {
	if _, err := lookExe("docker"); err != nil {
		return []finding{fix("docker", "not on PATH", "lease setup container")}
	}
	v, err := output("docker", "info", "--format", "{{.ServerVersion}}")
	if err != nil {
		return []finding{fix("docker", "docker info: "+err.Error(), "sudo systemctl start docker, and the docker group")}
	}
	return []finding{ok("docker " + v)}
}

// sysvIDs reads the user's segments and semaphore sets from /proc/sysvipc:
//
//	shm: key shmid perms size cpid lpid nattch uid gid cuid cgid …
//	sem: key semid perms nsems uid gid cuid cgid …
func sysvIDs() ([]ipcID, error) {
	me := strconv.Itoa(os.Getuid())
	var out []ipcID
	for _, t := range []struct {
		kind byte
		file string
		uid  int
	}{{'m', "/proc/sysvipc/shm", 7}, {'s', "/proc/sysvipc/sem", 4}} {
		b, err := os.ReadFile(t.file)
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(b), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) <= t.uid || f[t.uid] != me {
				continue
			}
			key, err1 := strconv.ParseInt(f[0], 10, 64)
			id, err2 := strconv.ParseInt(f[1], 10, 64)
			if err1 != nil || err2 != nil {
				continue
			}
			i := ipcID{kind: t.kind, key: int64(int32(key)), id: id}
			if t.kind == 'm' {
				i.cpid, _ = strconv.Atoi(f[4])
				i.nattch, _ = strconv.Atoi(f[6])
			}
			out = append(out, i)
		}
	}
	return out, nil
}

// cwds is every working directory this user may read, from /proc.
func cwds() map[int]string {
	out := map[int]string{}
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if cwd, err := os.Readlink(filepath.Join("/proc", e.Name(), "cwd")); err == nil {
			out[pid] = cwd
		}
	}
	return out
}

// foreignContainers lists Docker containers without lease's mark.
func foreignContainers(leases map[core.LeaseID]bool) []finding {
	if _, err := lookExe("docker"); err != nil {
		return []finding{ok("docker containers: no engine")}
	}
	s, err := output("docker", "ps", "-a", "--format", "{{.Names}}\t{{.State}}\t{{.Label \""+container.LabelMark+"\"}}")
	if err != nil {
		return []finding{fix("docker containers", "docker ps -a: "+err.Error(), "docker ps -a")}
	}
	var objs []listed
	for _, line := range strings.Split(s, "\n") {
		f := strings.SplitN(line, "\t", 3)
		if len(f) < 2 {
			continue
		}
		o := listed{name: f[0], state: f[1], labels: map[string]string{}, labelsRead: true}
		if len(f) == 3 && f[2] != "" {
			o.labels[container.LabelMark] = f[2]
		}
		objs = append(objs, o)
	}
	return unmarked("docker", "docker rm -f", objs, leases)
}

// launchdStrays: no launchd on Linux.
func launchdStrays(core.AbsPath, string) []finding { return nil }

// spotlight: Linux has no Spotlight.
func spotlight(_, _ []string) []finding { return nil }

// restartDaemon is the command that restarts the daemon under label; its
// socket starts it again on the next call.
func restartDaemon(label string) string { return "systemctl --user stop " + label + ".service" }
