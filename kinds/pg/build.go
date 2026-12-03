package pg

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/platform"
)

// StopGrace bounds a cluster's fast shutdown before KILL. A fast shutdown
// with 22 clients took 0.12 to 0.23 s (P2), so it is no recipe parameter.
const StopGrace = 60 * time.Second

// NewStore is the template store under the lease root, cloning by the
// platform (clonefile on APFS, a copy on ext4).
func NewStore(p platform.Platform) *Store {
	return &Store{Dir: core.AbsPath(filepath.Join(string(p.Layout().Root), "tpl")), Clone: p.Clone}
}

// ErrLeftovers: what an earlier start left could not be stopped, so it may
// still run, and nothing was started over it.
var ErrLeftovers = errors.New("leftovers survive")

// Start runs a pg Template step, its templates expanded: it stops what a
// start a crash cut left, then clones the template into <Into>/pg, building
// it in the step's unit when the store has none. env is the step's
// environment as the executor gives it to any process of the step.
//
// The clone lands under a temporary name and is renamed to pg whole, so an
// existing pg is always a complete clone of this lease's frozen key, which
// Postgres may since have written to: it is kept, never cloned over. That
// holds even when the journal lost the clone's record (no fsync precedes
// it) or the lease was rebuilt from a plan.json written before it.
func (s *Store) Start(ctx context.Context, p platform.Platform, k core.Key, t core.Template, env []string) (core.Cloned, Got, error) {
	if err := p.Kill(k, t.Name, "INT", StopGrace); err != nil {
		return core.Cloned{}, Got{}, fmt.Errorf("%w: %v", ErrLeftovers, err)
	}
	var sp spec
	if err := json.Unmarshal(t.Spec, &sp); err != nil {
		return core.Cloned{}, Got{}, fmt.Errorf("template spec: %w", err)
	}
	into := t.Into.String()
	lease := filepath.Join(string(p.Layout().Root), string(k))
	if fi, err := os.Lstat(into); err != nil || !fi.IsDir() || filepath.Dir(into) != lease { // I14: a real folder of the lease
		return core.Cloned{}, Got{}, fmt.Errorf("template %s: %s is not a folder of %s (%v)", t.Name, into, lease, err)
	}
	dst := filepath.Join(into, ClusterDir)
	if _, err := os.Lstat(dst); err == nil {
		return core.Cloned{Key: t.Key}, Got{}, nil
	}
	cut, _ := filepath.Glob(filepath.Join(into, ".clone-*"))
	for _, c := range cut { // a clone a crash cut
		if err := os.RemoveAll(c); err != nil {
			return core.Cloned{}, Got{}, err
		}
	}
	vars := map[string]string{}
	for _, v := range t.Vars {
		vars[v.Key] = v.Value.String()
	}
	tmp := filepath.Join(into, fmt.Sprintf(".clone-%d", time.Now().UnixNano()))
	b := builder{p: p, k: k, step: t.Name, env: env, sp: sp, port: vars["port"], sock: vars["sock"]}
	got, err := s.Materialize(ctx, t.Key, t.Family, core.AbsPath(tmp), b.build)
	if err == nil {
		err = os.Rename(tmp, dst)
	}
	if err != nil {
		os.RemoveAll(tmp)
		return core.Cloned{}, got, err
	}
	return core.Cloned{Key: t.Key, Mode: got.Mode}, got, nil
}

// builder makes one template cluster in a lease's template step (§5.1):
// initdb, a temporary postmaster on the lease's own port and socket folder,
// the first database with its extensions and comment, the recipe's run
// against it, the other databases from it, a checkpoint and a fast shutdown.
type builder struct {
	p          platform.Platform
	k          core.Key
	step       string
	env        []string
	sp         spec
	port, sock string
	log        *os.File
}

func (b *builder) build(ctx context.Context, dst core.AbsPath) (err error) {
	tmp := string(core.TmpDir(b.p.Layout().Root, b.k, b.step))
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	if b.log, err = os.OpenFile(filepath.Join(tmp, "build.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err != nil {
		return err
	}
	defer b.log.Close()
	defer func() {
		if err != nil {
			err = fmt.Errorf("template build: %w%s", err, tail(filepath.Join(tmp, "build.log")))
		}
	}()
	sp := b.sp
	args := []string{b.bin("initdb"), "-D", string(dst), "-U", sp.User, "-E", "UTF8", "--locale=C", "--auth-local=trust"}
	if num(sp.Major) >= 17 {
		args = append(args, "--locale-provider=builtin", "--builtin-locale=C.UTF-8")
	}
	if sp.Password != "" {
		pw := filepath.Join(tmp, "pwfile")
		if err := os.WriteFile(pw, []byte(sp.Password+"\n"), 0o600); err != nil {
			return err
		}
		defer os.Remove(pw)
		args = append(args, "--auth-host=scram-sha-256", "--pwfile="+pw)
	} else {
		args = append(args, "--auth-host=trust")
	}
	if err := b.run(ctx, b.bin("initdb"), args, b.env, ""); err != nil {
		return err
	}
	pm, err := b.p.Spawn(b.k, b.step, platform.SpawnSpec{
		Exe:  core.AbsPath(b.bin("postgres")),
		Argv: []string{b.bin("postgres"), "-D", string(dst), "-p", b.port, "-k", b.sock, "-c", "listen_addresses=127.0.0.1"},
		Env:  b.env, Stdio: [3]*os.File{nil, b.log, b.log},
	})
	if err != nil {
		return err
	}
	defer func() {
		if err != nil { // stop the temporary postmaster fast, so it removes its own SysV ids
			b.p.Kill(b.k, b.step, "INT", StopGrace)
			ReclaimCluster(dst)
		}
	}()
	if err := b.ready(ctx, pm, dst); err != nil {
		return err
	}
	first, others := sp.Databases[0], sp.Databases[1:]
	var sql strings.Builder
	if first != "postgres" {
		fmt.Fprintf(&sql, "CREATE DATABASE %s;\n", qi(first))
	}
	if err := b.psql(ctx, "postgres", sql.String()); err != nil {
		return err
	}
	sql.Reset()
	for _, e := range sp.Extensions {
		fmt.Fprintf(&sql, "CREATE EXTENSION IF NOT EXISTS %s;\n", qi(e))
	}
	if sp.Comment != "" {
		fmt.Fprintf(&sql, "COMMENT ON DATABASE %s IS %s;\n", qi(first), qs(sp.Comment))
	}
	if err := b.psql(ctx, first, sql.String()); err != nil {
		return err
	}
	if r := sp.Run; r != nil {
		env := append([]string(nil), b.env...)
		u := dbURL(sp.User, sp.Password, b.port, first)
		for _, v := range r.Env {
			env = setEnv(env, v.Key, strings.ReplaceAll(v.Value.String(), "${url}", u))
		}
		if err := b.run(ctx, r.Argv[0], r.Argv, env, string(r.Cwd)); err != nil {
			return fmt.Errorf("template run %s: %w", strings.Join(r.Argv, " "), err)
		}
	}
	sql.Reset()
	for _, db := range others {
		fmt.Fprintf(&sql, "CREATE DATABASE %s TEMPLATE %s;\n", qi(db), qi(first))
		if sp.Comment != "" {
			fmt.Fprintf(&sql, "COMMENT ON DATABASE %s IS %s;\n", qi(db), qs(sp.Comment))
		}
	}
	sql.WriteString("CHECKPOINT;\n")
	if err := b.psql(ctx, "postgres", sql.String()); err != nil {
		return err
	}
	if err := b.p.Kill(b.k, b.step, "INT", StopGrace); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(string(dst), "postmaster.pid")); err == nil {
		return errors.New("the temporary postmaster did not shut down cleanly")
	}
	return nil
}

// bin is a tool of the toolchain. It is also argv[0]: initdb finds its
// postgres from argv[0], and a bare name would search PATH, where another
// major may come first.
func (b *builder) bin(name string) string { return filepath.Join(string(b.sp.Bin), name) }

// run starts one program in the step's unit and waits for it to exit 0.
func (b *builder) run(ctx context.Context, exe string, argv, env []string, dir string) error {
	fmt.Fprintf(b.log, "$ %s\n", strings.Join(argv, " "))
	x, err := platform.RunToExit(ctx, b.p, b.k, b.step, platform.SpawnSpec{
		Exe: core.AbsPath(exe), Argv: argv, Env: env, Dir: core.AbsPath(dir), Stdio: [3]*os.File{nil, b.log, b.log},
	}, platform.LeaveUnit) // build's failure stops the unit by INT
	var over *platform.Overran
	switch {
	case errors.As(err, &over):
		return context.Cause(ctx)
	case err != nil:
		return err
	case x.Code != 0 || x.Signal != "":
		return fmt.Errorf("%s exited %d%s", filepath.Base(argv[0]), x.Code, sig(x.Signal))
	}
	return nil
}

// psql runs a script on db over the socket, stopping at its first error.
func (b *builder) psql(ctx context.Context, db, script string) error {
	if script == "" {
		return nil
	}
	f := filepath.Join(string(core.TmpDir(b.p.Layout().Root, b.k, b.step)), "build.sql")
	if err := os.WriteFile(f, []byte(script), 0o600); err != nil {
		return err
	}
	return b.run(ctx, b.bin("psql"), []string{b.bin("psql"), "-X", "-q", "-v", "ON_ERROR_STOP=1", "-h", b.sock, "-p", b.port, "-U", b.sp.User, "-d", db, "-f", f}, b.env, "")
}

// ready waits until postmaster.pid says the postmaster accepts connections.
func (b *builder) ready(ctx context.Context, pm core.ProcHandle, dst core.AbsPath) error {
	exit := b.p.Watch(pm)
	pid := filepath.Join(string(dst), "postmaster.pid")
	for {
		if raw, err := os.ReadFile(pid); err == nil {
			if lines := strings.Split(string(raw), "\n"); len(lines) > 7 && strings.TrimSpace(lines[7]) == "ready" {
				return nil
			}
		}
		select {
		case x := <-exit:
			return fmt.Errorf("the temporary postmaster exited %d%s", x.Code, sig(x.Signal))
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func sig(s core.Signal) string {
	if s == "" {
		return ""
	}
	return " by " + string(s)
}

// qi quotes an identifier; parse admits only [a-z_][a-z0-9_]*.
func qi(s string) string { return `"` + s + `"` }

// qs quotes a string literal (standard_conforming_strings is on).
func qs(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func setEnv(env []string, k, v string) []string {
	for i, kv := range env {
		if strings.HasPrefix(kv, k+"=") {
			env[i] = k + "=" + v
			return env
		}
	}
	return append(env, k+"="+v)
}

// tail is the log's last lines, for a failed build's cause.
func tail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil || len(b) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	var out bytes.Buffer
	for _, l := range lines {
		out.WriteString("\n| " + l)
	}
	return out.String()
}
