// Package apple is the container driver on the Mac: Apple `container`, one
// small VM per container (docs/design.md §5.1). Nothing runs while no
// container does: the driver starts the system services before an operation
// and stops them after the last one, only when no container at all runs, so
// a hand-made container is never stopped. It stops the image builder when
// its last build ends, and passes --platform on every pull, run and build.
package apple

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
	"sync"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
)

// Config sets the CLI the driver runs.
type Config struct {
	Bin   string              // the `container` CLI; "" is the one on PATH
	Trace func(args []string) // called with every invocation's arguments, before it runs
}

// Driver is the apple driver. One per daemon: it counts its operations and
// builds in flight to know when the system and the builder may stop.
type Driver struct {
	cfg    Config
	mu     sync.Mutex // held while the system starts or stops
	active int
	builds int
}

func New(cfg Config) *Driver {
	if cfg.Bin == "" {
		cfg.Bin = "container"
	}
	return &Driver{cfg: cfg}
}

func (d *Driver) Name() string { return "apple" }
func (d *Driver) Version() int { return 1 }

// errNotFound is the CLI's answer for a missing container or image.
var errNotFound = errors.New("not found")

func (d *Driver) run(ctx context.Context, args ...string) ([]byte, error) {
	if d.cfg.Trace != nil {
		d.cfg.Trace(args)
	}
	cmd := exec.CommandContext(ctx, d.cfg.Bin, args...)
	cmd.WaitDelay = 5 * time.Second // a helper the CLI starts may hold its pipes open
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if strings.Contains(msg, "not found") {
			return nil, fmt.Errorf("%w: %s", errNotFound, firstLine(msg))
		}
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("container %s: %s", strings.Join(args[:min(2, len(args))], " "), firstLine(msg))
	}
	return out.Bytes(), nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

type status struct {
	Status    string `json:"status"`
	Resources struct {
		ContainersRunning int `json:"containersRunning"`
	} `json:"resources"`
}

// status reads the system's state; a stopped system answers "unregistered"
// with exit 1.
func (d *Driver) status(ctx context.Context) (status, error) {
	if d.cfg.Trace != nil {
		d.cfg.Trace([]string{"system", "status", "--format", "json"})
	}
	cmd := exec.CommandContext(ctx, d.cfg.Bin, "system", "status", "--format", "json")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	var s status
	if jerr := json.Unmarshal(out, &s); jerr != nil {
		if err == nil {
			err = jerr
		}
		return s, fmt.Errorf("container system status: %w", err)
	}
	return s, nil
}

// begin starts the system services if they are down; end stops them once
// no operation of this driver is in flight, no build runs, and no container
// at all runs.
func (d *Driver) begin(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, err := d.status(ctx)
	if err != nil {
		return err
	}
	if s.Status != "running" {
		if _, err := d.run(ctx, "system", "start", "--disable-kernel-install"); err != nil {
			return err
		}
	}
	d.active++
	return nil
}

func (d *Driver) end() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.active--
	if d.active > 0 || d.builds > 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // bounded: it holds the lock
	defer cancel()
	s, err := d.status(ctx)
	if err != nil || s.Status != "running" || s.Resources.ContainersRunning > 0 {
		return
	}
	d.run(ctx, "system", "stop") // stops every running container: only reached when none runs
}

func (d *Driver) Resolve(ctx context.Context, ref, platform string) (string, error) {
	if err := d.begin(ctx); err != nil {
		return "", err
	}
	defer d.end()
	if _, err := d.run(ctx, "image", "pull", "--platform", platform, "--progress", "none", ref); err != nil {
		return "", err
	}
	out, err := d.run(ctx, "image", "inspect", ref)
	if err != nil {
		return "", err
	}
	var imgs []struct {
		Configuration struct {
			Descriptor struct{ Digest string } `json:"descriptor"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(out, &imgs); err != nil || len(imgs) != 1 || imgs[0].Configuration.Descriptor.Digest == "" {
		return "", fmt.Errorf("image inspect %s: no digest", ref)
	}
	return container.Repo(ref) + "@" + imgs[0].Configuration.Descriptor.Digest, nil
}

func (d *Driver) Create(ctx context.Context, k core.Key, m core.LeaseMark, s container.Spec) (core.DriverHandle, error) {
	if err := d.begin(ctx); err != nil {
		return core.DriverHandle{}, err
	}
	defer d.end()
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
		if _, err := d.run(ctx, "delete", "--force", name); err != nil {
			return h, err
		}
	}
	image := s.Image
	if s.Build != nil {
		if image, err = d.build(ctx, name, m, s); err != nil {
			return h, err
		}
	}
	args := []string{"run", "-d", "--platform", s.Platform,
		"--label", core.MarkLabel(m), "--label", container.LabelSpec + "=" + want, "--name", name}
	if s.CPUs > 0 {
		args = append(args, "--cpus", strconv.Itoa(s.CPUs))
	}
	if s.MemoryMiB > 0 {
		args = append(args, "--memory", strconv.FormatInt(s.MemoryMiB, 10)+"M")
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
	args = append(args, "--progress", "none", image)
	_, err = d.run(ctx, append(args, s.Cmd...)...)
	return h, err
}

// build builds the image tagged with the object's name and its mark, then
// stops the builder once no build of this driver runs.
func (d *Driver) build(ctx context.Context, name string, m core.LeaseMark, s container.Spec) (string, error) {
	d.mu.Lock()
	d.builds++
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.builds--; d.builds == 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // bounded: it holds the lock
			defer cancel()
			d.run(ctx, "builder", "stop")
		}
	}()
	args := []string{"build", "--platform", s.Platform, "--label", core.MarkLabel(m), "-t", name, "--progress", "plain"}
	if s.Build.File != "" {
		args = append(args, "-f", s.Build.File)
	}
	if _, err := d.run(ctx, append(args, s.Build.Context)...); err != nil {
		return "", err
	}
	return name, nil
}

func (d *Driver) Observe(ctx context.Context, k core.Key, m core.LeaseMark) (container.Object, bool, error) {
	if err := d.begin(ctx); err != nil {
		return container.Object{}, false, err
	}
	defer d.end()
	o, found, err := d.inspect(ctx, container.Name(k, m.Step))
	if err != nil || !found || !o.Carries(m) {
		return container.Object{}, false, err
	}
	return o, true, nil
}

func (d *Driver) Stop(ctx context.Context, k core.Key, m core.LeaseMark) error {
	if err := d.begin(ctx); err != nil {
		return err
	}
	defer d.end()
	name := container.Name(k, m.Step)
	o, found, err := d.inspect(ctx, name)
	if err != nil || !found || !o.Running || !o.Carries(m) {
		return err
	}
	_, err = d.run(ctx, "stop", name)
	return err
}

func (d *Driver) Destroy(ctx context.Context, k core.Key, m core.LeaseMark) error {
	if err := d.begin(ctx); err != nil {
		return err
	}
	defer d.end()
	name := container.Name(k, m.Step)
	o, found, err := d.inspect(ctx, name)
	if err != nil {
		return err
	}
	if found && o.Carries(m) { // reread in this call (I3)
		if _, err := d.run(ctx, "delete", "--force", name); err != nil && !errors.Is(err, errNotFound) {
			return err
		}
	}
	return d.dropBuilt(ctx, name, m)
}

// dropBuilt removes the image built for this object: tagged with its name
// and labelled with its mark. A pulled image never carries either.
func (d *Driver) dropBuilt(ctx context.Context, name string, m core.LeaseMark) error {
	out, err := d.run(ctx, "image", "inspect", name)
	if errors.Is(err, errNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var imgs []struct {
		Variants []struct {
			Config struct {
				Config struct {
					Labels map[string]string `json:"Labels"`
				} `json:"config"`
			} `json:"config"`
		} `json:"variants"`
	}
	if err := json.Unmarshal(out, &imgs); err != nil || len(imgs) != 1 {
		return fmt.Errorf("image inspect %s: %v", name, err)
	}
	if len(imgs[0].Variants) == 0 {
		return nil // no label to reread: left alone
	}
	for _, v := range imgs[0].Variants {
		if !(container.Object{Labels: v.Config.Config.Labels}).Carries(m) {
			return nil // not built by this lease: left alone
		}
	}
	_, err = d.run(ctx, "image", "delete", name)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

func (d *Driver) List(ctx context.Context, all bool) ([]container.Object, error) {
	var out []byte
	var err error
	if all {
		if err := d.begin(ctx); err != nil {
			return nil, err
		}
		defer d.end()
		out, err = d.run(ctx, "ls", "-a", "--format", "json")
	} else {
		out, err = d.running(ctx)
	}
	if err != nil || out == nil {
		return nil, err
	}
	listed, err := parse(out)
	if err != nil {
		return nil, err
	}
	var objs []container.Object
	for _, o := range listed {
		if _, ok := o.Labels[container.LabelMark]; ok {
			objs = append(objs, o)
		}
	}
	return objs, nil
}

func (d *Driver) Logs(ctx context.Context, k core.Key, m core.LeaseMark, n int) ([]string, error) {
	if err := d.begin(ctx); err != nil {
		return nil, err
	}
	defer d.end()
	name := container.Name(k, m.Step)
	o, found, err := d.inspect(ctx, name)
	if err != nil || !found || !o.Carries(m) {
		return nil, err
	}
	out, err := d.run(ctx, "logs", "-n", strconv.Itoa(n), name)
	if err != nil {
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n"), nil
}

// running lists the running containers without starting the system: a
// system that is down, or a CLI that is not installed, runs none. It holds
// the lock, so the system cannot stop under it.
func (d *Driver) running(ctx context.Context) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, err := d.status(ctx)
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if s.Status != "running" {
		return nil, nil
	}
	return d.run(ctx, "ls", "--format", "json")
}

func (d *Driver) inspect(ctx context.Context, name string) (container.Object, bool, error) {
	out, err := d.run(ctx, "inspect", name)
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

// apiObject is what `container ls` and `container inspect` print for one
// container (1.7.1).
type apiObject struct {
	Configuration struct {
		ID             string            `json:"id"`
		Labels         map[string]string `json:"labels"`
		PublishedPorts []struct {
			HostAddress   string `json:"hostAddress"`
			HostPort      uint16 `json:"hostPort"`
			ContainerPort uint16 `json:"containerPort"`
		} `json:"publishedPorts"`
		Resources struct {
			CPUs          int   `json:"cpus"`
			MemoryInBytes int64 `json:"memoryInBytes"`
		} `json:"resources"`
	} `json:"configuration"`
	Status struct {
		State    string `json:"state"`
		Networks []struct {
			IPv4Address string `json:"ipv4Address"`
		} `json:"networks"`
	} `json:"status"`
}

func parse(out []byte) ([]container.Object, error) {
	var api []apiObject
	if err := json.Unmarshal(out, &api); err != nil {
		return nil, err
	}
	objs := make([]container.Object, 0, len(api))
	for _, a := range api {
		c := a.Configuration
		o := container.Object{
			Name: c.ID, Labels: c.Labels, Running: a.Status.State == "running",
			CPUs: c.Resources.CPUs, MemoryB: c.Resources.MemoryInBytes,
		}
		for _, n := range a.Status.Networks {
			if p, err := netip.ParsePrefix(n.IPv4Address); err == nil && o.Running {
				o.IP = p.Addr()
				break
			}
		}
		for _, p := range c.PublishedPorts {
			addr, err := netip.ParseAddr(p.HostAddress)
			if err != nil {
				addr = netip.IPv4Unspecified()
			}
			o.Ports = append(o.Ports, container.Published{Host: netip.AddrPortFrom(addr, p.HostPort), Container: p.ContainerPort})
		}
		objs = append(objs, o)
	}
	return objs, nil
}
