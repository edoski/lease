// Package docker is the container driver on Linux: the machine's native
// dockerd, a system service outside lease (docs/design.md §5.1). It passes
// --platform on every pull, run and build, and never changes the Docker
// context.
package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/netip"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
)

// Config sets the CLI the driver runs.
type Config struct {
	Bin   string              // the `docker` CLI; "" is the one on PATH
	Trace func(args []string) // called with every invocation's arguments, before it runs
}

type Driver struct{ cfg Config }

func New(cfg Config) *Driver {
	if cfg.Bin == "" {
		cfg.Bin = "docker"
	}
	return &Driver{cfg: cfg}
}

func (d *Driver) Name() string { return "docker" }
func (d *Driver) Version() int { return 1 }

var errNotFound = errors.New("not found")

func (d *Driver) run(ctx context.Context, args ...string) ([]byte, error) {
	if d.cfg.Trace != nil {
		d.cfg.Trace(args)
	}
	cmd := exec.CommandContext(ctx, d.cfg.Bin, args...)
	cmd.WaitDelay = 5 * time.Second
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		msg := strings.TrimSpace(errb.String())
		if strings.Contains(strings.ToLower(msg), "no such") {
			return nil, fmt.Errorf("%w: %s", errNotFound, firstLine(msg))
		}
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("docker %s: %s", strings.Join(args[:min(2, len(args))], " "), firstLine(msg))
	}
	return out.Bytes(), nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

func (d *Driver) Resolve(ctx context.Context, ref, platform string) (string, error) {
	if _, err := d.run(ctx, "pull", "--platform", platform, "-q", ref); err != nil {
		return "", err
	}
	out, err := d.run(ctx, "image", "inspect", "--format", "{{json .RepoDigests}}", ref)
	if err != nil {
		return "", err
	}
	var digests []string
	if err := json.Unmarshal(out, &digests); err != nil || len(digests) == 0 {
		return "", fmt.Errorf("image inspect %s: no digest", ref)
	}
	_, digest, ok := strings.Cut(digests[0], "@")
	if !ok {
		return "", fmt.Errorf("image inspect %s: digest %q", ref, digests[0])
	}
	return container.Repo(ref) + "@" + digest, nil
}

func (d *Driver) Create(ctx context.Context, k core.Key, m core.LeaseMark, s container.Spec) (core.DriverHandle, error) {
	name := container.Name(k, m.Step)
	h := container.Handle(d, k, m.Step)
	want := container.SpecHash(s)
	o, found, err := d.inspect(ctx, name)
	if err != nil {
		return h, err
	}
	if found {
		if !o.Carries(m) {
			return h, fmt.Errorf("%s exists without the mark %s: left alone", name, core.MarkLabel(m))
		}
		if o.Labels[container.LabelSpec] == want {
			if !o.Running {
				_, err = d.run(ctx, "start", name)
			}
			return h, err
		}
		if _, err := d.run(ctx, "rm", "-fv", name); err != nil {
			return h, err
		}
	}
	image := s.Image
	if s.Build != nil {
		args := []string{"build", "--platform", s.Platform, "--label", core.MarkLabel(m), "-t", name, "-q"}
		if s.Build.File != "" {
			args = append(args, "-f", s.Build.File)
		}
		if _, err := d.run(ctx, append(args, s.Build.Context)...); err != nil {
			return h, err
		}
		image = name
	}
	args := []string{"run", "-d", "--platform", s.Platform,
		"--label", core.MarkLabel(m), "--label", container.LabelSpec + "=" + want, "--name", name}
	if s.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(s.CPUs))
	}
	if s.MemoryMiB > 0 {
		args = append(args, "--memory", strconv.FormatInt(s.MemoryMiB, 10)+"m")
	}
	for _, p := range s.Ports {
		hp, err := p.HostPort()
		if err != nil {
			return h, err
		}
		args = append(args, "-p", fmt.Sprintf("127.0.0.1:%d:%d", hp, p.Container))
	}
	if s.Data != nil {
		args = append(args, "-v", s.Data.Host+":"+s.Data.Path)
	}
	for _, e := range s.Env {
		args = append(args, "-e", e)
	}
	_, err = d.run(ctx, append(append(args, image), s.Cmd...)...)
	return h, err
}

func (d *Driver) Observe(ctx context.Context, k core.Key, m core.LeaseMark) (container.Object, bool, error) {
	o, found, err := d.inspect(ctx, container.Name(k, m.Step))
	if err != nil || !found || !o.Carries(m) {
		return container.Object{}, false, err
	}
	return o, true, nil
}

func (d *Driver) Stop(ctx context.Context, k core.Key, m core.LeaseMark) error {
	name := container.Name(k, m.Step)
	o, found, err := d.inspect(ctx, name)
	if err != nil || !found || !o.Running || !o.Carries(m) {
		return err
	}
	_, err = d.run(ctx, "stop", name)
	return err
}

func (d *Driver) Destroy(ctx context.Context, k core.Key, m core.LeaseMark) error {
	name := container.Name(k, m.Step)
	o, found, err := d.inspect(ctx, name)
	if err != nil {
		return err
	}
	if found && o.Carries(m) { // reread in this call (I3)
		if _, err := d.run(ctx, "rm", "-fv", name); err != nil && !errors.Is(err, errNotFound) {
			return err
		}
	}
	out, err := d.run(ctx, "image", "inspect", "--format", "{{json .Config.Labels}}", name)
	if errors.Is(err, errNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var labels map[string]string
	if err := json.Unmarshal(out, &labels); err != nil {
		return fmt.Errorf("image inspect %s: %w", name, err)
	}
	if !(container.Object{Labels: labels}).Carries(m) {
		return nil // not built by this lease: left alone
	}
	_, err = d.run(ctx, "image", "rm", name)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

func (d *Driver) List(ctx context.Context, all bool) ([]container.Object, error) {
	args := []string{"ps", "-q", "--no-trunc", "--filter", "label=" + container.LabelMark}
	if all {
		args = append(args, "-a")
	}
	// A container removed between the list and the inspect fails the
	// inspect: list again.
	for try := 1; ; try++ {
		out, err := d.run(ctx, args...)
		if (errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist)) && !all {
			return nil, nil // no docker, nothing runs
		}
		if err != nil {
			return nil, err
		}
		ids := strings.Fields(string(out))
		if len(ids) == 0 {
			return nil, nil
		}
		out, err = d.run(ctx, append([]string{"inspect", "--type", "container"}, ids...)...)
		if errors.Is(err, errNotFound) && try < 3 {
			continue
		}
		if err != nil {
			return nil, err
		}
		return parse(out)
	}
}

func (d *Driver) Logs(ctx context.Context, k core.Key, m core.LeaseMark, n int) ([]string, error) {
	name := container.Name(k, m.Step)
	o, found, err := d.inspect(ctx, name)
	if err != nil || !found || !o.Carries(m) {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, d.cfg.Bin, "logs", "--tail", strconv.Itoa(n), name)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("docker logs: %v", err)
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n"), nil
}

func (d *Driver) inspect(ctx context.Context, name string) (container.Object, bool, error) {
	out, err := d.run(ctx, "inspect", "--type", "container", name)
	if errors.Is(err, errNotFound) {
		return container.Object{}, false, nil
	}
	if err != nil {
		return container.Object{}, false, err
	}
	objs, err := parse(out)
	if err != nil || len(objs) != 1 || objs[0].Name != name {
		return container.Object{}, false, fmt.Errorf("inspect %s: %d objects, %v", name, len(objs), err)
	}
	return objs[0], true, nil
}

// apiObject is what `docker inspect` prints for one container.
type apiObject struct {
	Name   string
	Config struct {
		Labels map[string]string
	}
	State struct {
		Running bool
	}
	HostConfig struct {
		NanoCpus     int64
		Memory       int64
		PortBindings map[string][]struct {
			HostIp   string
			HostPort string
		}
	}
	NetworkSettings struct {
		Networks map[string]struct {
			IPAddress string
		}
	}
}

func parse(out []byte) ([]container.Object, error) {
	var api []apiObject
	if err := json.Unmarshal(out, &api); err != nil {
		return nil, err
	}
	objs := make([]container.Object, 0, len(api))
	for _, a := range api {
		o := container.Object{
			Name: strings.TrimPrefix(a.Name, "/"), Labels: a.Config.Labels, Running: a.State.Running,
			CPUs: int(a.HostConfig.NanoCpus / 1e9), MemoryB: a.HostConfig.Memory,
		}
		for _, n := range a.NetworkSettings.Networks {
			if ip, err := netip.ParseAddr(n.IPAddress); err == nil && o.Running {
				o.IP = ip
				break
			}
		}
		for spec, binds := range a.HostConfig.PortBindings {
			port, proto, _ := strings.Cut(spec, "/")
			cp, err := strconv.ParseUint(port, 10, 16)
			if err != nil || proto != "tcp" {
				continue
			}
			for _, b := range binds {
				hp, err := strconv.ParseUint(b.HostPort, 10, 16)
				if err != nil {
					continue
				}
				addr, err := netip.ParseAddr(b.HostIp)
				if err != nil {
					addr = netip.IPv4Unspecified()
				}
				o.Ports = append(o.Ports, container.Published{Host: netip.AddrPortFrom(addr, uint16(hp)), Container: uint16(cp)})
			}
		}
		objs = append(objs, o)
	}
	return objs, nil
}
