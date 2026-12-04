package docker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kinds/container"
	"github.com/edoski/lease/kinds/container/drivertest"
)

// The real-engine tests run only with LEASE_DOCKER=1, on Linux with dockerd
// and the user in group docker, as on OVH.
const image = "docker.io/library/busybox:1.37"

func engine(t *testing.T) {
	t.Helper()
	if os.Getenv("LEASE_DOCKER") != "1" {
		t.Skip("LEASE_DOCKER=1 runs the Docker checks")
	}
}

type tracer struct {
	mu   sync.Mutex
	runs [][]string
}

func (tr *tracer) add(args []string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.runs = append(tr.runs, slices.Clone(args))
}

func raw(args ...string) ([]byte, error) { return exec.Command("docker", args...).CombinedOutput() }

func names() ([]string, error) {
	out, err := raw("ps", "--format", "{{.Names}}")
	return strings.Fields(string(out)), err
}

func kind(d *Driver) container.Kind {
	return container.Kind{Driver: d, Platform: "linux/" + runtime.GOARCH}
}

func TestSuite(t *testing.T) {
	engine(t)
	tr := &tracer{}
	d := New(Config{Trace: tr.add})
	drivertest.Run(t, drivertest.Harness{Kind: kind(d), Image: image, Raw: raw, Names: names, Log: t.Logf})
	checkPlatform(t, tr)
}

func checkPlatform(t *testing.T, tr *tracer) {
	t.Helper()
	tr.mu.Lock()
	defer tr.mu.Unlock()
	counts := map[string]int{}
	for _, args := range tr.runs {
		switch args[0] {
		case "run", "build", "pull":
			counts[args[0]]++
			if !slices.Contains(args, "--platform") {
				t.Errorf("%v runs without --platform", args)
			}
		}
	}
	t.Logf("--platform on every pull, run and build: %v", counts)
}

// TestBuild: a built image runs, and Destroy removes it and no pulled one.
func TestBuild(t *testing.T) {
	engine(t)
	tr := &tracer{}
	d := New(Config{Trace: tr.add})
	k := kind(d)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte("FROM "+image+"\nRUN echo built > /built\nCMD [\"sleep\", \"600\"]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	l := drivertest.Lower(t, k, map[string]any{"build": map[string]any{"context": dir, "file": "Containerfile"}})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if _, err := k.StartObject(ctx, l.Key, l.Mark, l.Spec); err != nil {
		t.Fatal(err)
	}
	defer k.DestroyObject(ctx, l.Key, l.Mark)
	if out, err := raw("exec", container.Name(l.Key, l.Mark.Step), "cat", "/built"); err != nil || strings.TrimSpace(string(out)) != "built" {
		t.Fatalf("built image: %q %v", out, err)
	}
	if err := k.DestroyObject(ctx, l.Key, l.Mark); err != nil {
		t.Fatal(err)
	}
	if _, err := raw("image", "inspect", container.Name(l.Key, l.Mark.Step)); err == nil {
		t.Fatal("Destroy left the built image")
	}
	if _, err := raw("image", "inspect", image); err != nil {
		t.Fatal("Destroy removed the pulled base image")
	}
	checkPlatform(t, tr)
}

// TestOOMScore: a container lease starts runs at [memory] oom_score_adj,
// which dockerd sets on its processes, so the kernel kills it before an
// agent, as it does lease's own processes.
func TestOOMScore(t *testing.T) {
	engine(t)
	k := kind(New(Config{OOMScoreAdj: 1000}))
	l := drivertest.Lower(t, k, map[string]any{"image": image, "cmd": []any{"sleep", "600"}})
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if _, err := k.StartObject(ctx, l.Key, l.Mark, l.Spec); err != nil {
		t.Fatal(err)
	}
	defer k.DestroyObject(ctx, l.Key, l.Mark)
	out, err := raw("exec", container.Name(l.Key, l.Mark.Step), "cat", "/proc/1/oom_score_adj")
	if err != nil || strings.TrimSpace(string(out)) != "1000" {
		t.Fatalf("the container's oom_score_adj: %q %v, want 1000", out, err)
	}
}

func TestParse(t *testing.T) {
	out := `[{"Name":"/lease-abcde-ctr","Config":{"Image":"busybox@sha256:1","Labels":{"lease.mark":"s3-abcde/ctr"}},
	"State":{"Status":"running","Running":true},
	"HostConfig":{"NanoCpus":2000000000,"Memory":268435456,"PortBindings":{"8080/tcp":[{"HostIp":"127.0.0.1","HostPort":"24999"}]}},
	"NetworkSettings":{"Networks":{"bridge":{"IPAddress":"172.17.0.2"}}}}]`
	objs, err := parse([]byte(out))
	if err != nil || len(objs) != 1 {
		t.Fatal(objs, err)
	}
	o := objs[0]
	if !o.Carries(core.LeaseMark{ID: "s3-abcde", Step: "ctr"}) || o.Name != "lease-abcde-ctr" || !o.Running || o.CPUs != 2 || o.MemoryB != 256<<20 ||
		o.IP.String() != "172.17.0.2" || len(o.Ports) != 1 || o.Ports[0].Host.String() != "127.0.0.1:24999" || o.Ports[0].Container != 8080 {
		t.Fatalf("parsed %+v", o)
	}
}

// TestNoEngine: with no CLI installed, a running-only list is empty.
func TestNoEngine(t *testing.T) {
	d := New(Config{Bin: filepath.Join(t.TempDir(), "docker")})
	if objs, err := d.List(context.Background(), false); err != nil || objs != nil {
		t.Fatalf("List = %v, %v", objs, err)
	}
}
