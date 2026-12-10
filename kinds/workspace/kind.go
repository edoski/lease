// Package workspace is the `workspace` kind: a git checkout of a repo at a
// ref, made under one root and owned like any lease, so it goes when its
// owner ends (docs/workspace.md). Its removal never loses work: a checkout
// with uncommitted changes, a stash, an operation in progress, commits on no
// remote branch, or a path its owner keeps is parked whole under
// <root>/parked and named by lease doctor, never deleted.
package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/kind"
)

// KindName is the kind's name, `lease get workspace repo=… ref=…`, and its
// driver's.
const KindName = "workspace"

// Step is the name of the one object step of a workspace lease.
const Step = "workspace"

// Version is the driver version its handles carry.
const Version = 1

// ReadyWithin bounds a checkout's first fetch and clone.
const ReadyWithin core.Seconds = 1800

// Kind is the `workspace` kind over one root.
type Kind struct {
	Root string // where checkouts live, absolute; a folder named *.noindex keeps Spotlight out
	Logf func(format string, a ...any)
	// Users names the processes whose working folder is inside dir, which
	// a removal parks for; this OS's by default (users_<os>.go).
	Users func(dir string) ([]string, error)
}

// New is the kind over root.
func New(root string, logf func(format string, a ...any)) Kind {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return Kind{Root: root, Logf: logf, Users: users}
}

// RootOf is the workspace root of a machine: [workspace] root, else
// <lease root>/workspaces.noindex. The suffix is the one way, needing no
// root, to keep Spotlight from indexing a folder on macOS.
func RootOf(leaseRoot core.AbsPath, configured string) string {
	if configured != "" {
		return configured
	}
	return filepath.Join(string(leaseRoot), "workspaces.noindex")
}

func (Kind) Name() string       { return KindName }
func (Kind) DriverName() string { return KindName }

// Inert: a checkout is a folder, nothing runs, so an up one keeps no daemon
// alive. Its owner is asked at the next activation.
func (Kind) Inert() bool { return true }

// Spec is the object step's spec, frozen at get.
type Spec struct {
	Repo string   `json:"repo"`
	Ref  string   `json:"ref,omitempty"`
	Keep []string `json:"keep,omitempty"`
	PATH string   `json:"path,omitempty"` // the caller's, for git and its credential helpers
}

var (
	known   = []string{"repo", "ref", "keep"}
	refWord = regexp.MustCompile(`^[A-Za-z0-9._/@+-]+$`)
	scpLike = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9._-]+:[^/]`)
)

func badParams(f string, a ...any) *core.Refusal {
	return core.Refuse(core.ClassRefused, "bad params: "+f, a...)
}

// Lower plans one object step and its two exports: WORKSPACE, the
// checkout, and WORKSPACE_KEEP, the file whose lines name the checkout's
// paths to keep. repo is a URL, user@host:path, or an absolute path; ref a
// branch, tag or commit, the repo's default branch when absent; keep a
// comma list of paths or globs relative to the checkout.
func (k Kind) Lower(_ context.Context, params map[string]any, m kind.Machine) (kind.Lowered, *core.Refusal) {
	for key := range params {
		if !slices.Contains(known, key) {
			return kind.Lowered{}, badParams("workspace takes no %s; it takes repo, ref and keep", key)
		}
	}
	s := Spec{PATH: m.PATH}
	repo, ok := params["repo"].(string)
	if _, given := params["repo"]; given && !ok {
		return kind.Lowered{}, badParams("repo: want a string")
	}
	s.Repo = repo
	if rf := checkRepo(s.Repo); rf != nil {
		return kind.Lowered{}, rf
	}
	if v, ok := params["ref"]; ok {
		if s.Ref, ok = v.(string); !ok {
			return kind.Lowered{}, badParams("ref: want a string")
		}
		if !refWord.MatchString(s.Ref) || strings.HasPrefix(s.Ref, "-") || strings.Contains(s.Ref, "..") {
			return kind.Lowered{}, badParams("ref %q: want a branch, tag or commit", s.Ref)
		}
	}
	if v, ok := params["keep"]; ok {
		var items []string
		switch v := v.(type) {
		case string: // the CLI's words: a comma list
			items = strings.Split(v, ",")
		case []any: // a recipe's or a need's list
			for _, x := range v {
				str, ok := x.(string)
				if !ok {
					return kind.Lowered{}, badParams("keep: want a list of paths")
				}
				items = append(items, str)
			}
		default:
			return kind.Lowered{}, badParams("keep: want a list of paths")
		}
		for _, p := range items {
			if p = strings.TrimSpace(p); p == "" {
				continue
			}
			if _, err := globRE(p); !keepable(p) || err != nil {
				return kind.Lowered{}, badParams("keep %q: want paths or globs inside the checkout, relative to it", p)
			}
			s.Keep = append(s.Keep, p)
		}
	}
	resolved := map[string]string{"repo": s.Repo}
	if s.Ref != "" {
		resolved["ref"] = s.Ref
	}
	spec, _ := json.Marshal(s) // strings only: it cannot fail
	ident, _ := json.Marshal(map[string]any{"repo": s.Repo, "ref": s.Ref, "keep": s.Keep})
	plan := core.FrozenPlan{Root: m.Root, Resolved: resolved, Steps: []core.Step{
		core.Object{Name: Step, Driver: KindName, Spec: spec, ReadyWithin: ReadyWithin},
	}, Exports: []core.Export{
		{Key: "WORKSPACE", Value: core.MustWord("${out.path}")},
		{Key: "WORKSPACE_KEEP", Value: core.MustWord("${out.keep}")},
	}}
	return kind.Lowered{Plan: plan, Ident: KindName + " " + string(ident), Asked: kind.Asked(params, "repo", "ref")}, nil
}

func checkRepo(repo string) *core.Refusal {
	switch {
	case repo == "":
		return badParams("workspace needs repo=<url or absolute path>")
	case strings.HasPrefix(repo, "-") || strings.ContainsAny(repo, " \t\r\n"):
		return badParams("repo %q: want a URL or an absolute path", repo)
	case strings.Contains(repo, "://"), scpLike.MatchString(repo), filepath.IsAbs(repo):
		return nil
	}
	return badParams("repo %q: want a URL, user@host:path, or an absolute path", repo)
}

// keepable: a path or glob inside the checkout.
func keepable(p string) bool {
	if filepath.IsAbs(p) || strings.ContainsAny(p, "\n\r") {
		return false
	}
	c := path.Clean(p)
	return c != "." && c != ".." && !strings.HasPrefix(c, "../") && c != ".git" && !strings.HasPrefix(c, ".git/")
}

// DefaultName names a workspace lease after its repo, so one thread's
// checkouts of two repos are two leases: web-app for
// git@github.com:acme/web-app.git.
func (Kind) DefaultName(params map[string]any) string {
	repo, _ := params["repo"].(string)
	return Base(repo)
}

// Base is the checkout's folder name: the repo's last path element without
// .git, in the characters a lease name takes; "workspace" when none is left.
func Base(repo string) string {
	repo = strings.TrimRight(repo, "/")
	if i := strings.LastIndexAny(repo, "/:"); i >= 0 {
		repo = repo[i+1:]
	}
	repo = strings.TrimSuffix(repo, ".git")
	var b strings.Builder
	for _, c := range repo {
		if c == '-' || c == '_' || c == '.' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		}
	}
	out := strings.Trim(b.String(), ".")
	if len(out) > 48 {
		out = out[:48]
	}
	if out == "" {
		return KindName
	}
	return out
}

func failed(kindOf core.CauseKind, tail []string, f string, a ...any) *kind.Failed {
	return &kind.Failed{Cause: core.Cause{Kind: kindOf, Line: fmt.Sprintf(f, a...)}, Tail: tail}
}
