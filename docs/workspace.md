# Workspaces: checkouts lease owns

`lease get workspace repo=<url|abs path> [ref=<branch|tag|commit>] [keep=<path,…>] [name=N]` makes a git checkout under one root and gives it to the caller's owner, like any lease. When the owner ends (a T3 thread settled or deleted, a helper finished, `lease rm`), lease removes the checkout, unless removing it would lose work: then it parks it. No project knows about it; the kind is `kinds/workspace`.

```
$ lease get workspace repo=https://github.com/acme/app.git ref=dev
LEASE=app-k3j9x
WORKSPACE=/Users/me/.lease/workspaces.noindex/k3j9x/app
WORKSPACE_KEEP=/Users/me/.lease/workspaces.noindex/k3j9x/keep
```

- **Name.** A request with no `name=` is named after the repo (`app`), so one owner's checkouts of two repos are two leases; a second checkout of the same repo needs `name=`. Rerunning the same get returns the same checkout at once.
- **Ref.** A branch is checked out as that local branch, tracking `origin/<ref>`; a tag or commit detached; none is the repo's default branch. `origin` is the repo as asked.
- **Speed.** Each repo has one bare mirror under `<root>/.mirrors`; a checkout fetches it, then clones from it with hardlinked objects, under the mirror's lock, so a second checkout of a repo costs a fetch and a working tree. The mirror's HEAD follows the repo's default branch, and its gc runs only under the lock. Mirrors are never removed: one per repo URL as written.
- **A folder that is no lease's** at a new lease's key is left alone and the start fails.
- **Inert.** A checkout is a folder: nothing runs, so it keeps no daemon alive. Its owner is asked at the daemon's next activation, which any `lease` call on the machine starts.

## Removal: the reaping rule

At delete, lease rereads the checkout's mark (`<root>/<key>/lease.json`, its lease id, I3), fetches without pruning (bounded to a minute, so a branch pushed from elsewhere counts as pushed and a branch deleted after its merge keeps its remote-tracking ref), then runs every check with the git the caller's `PATH` found at get, never looking above the checkout for a repository, and removes the folder only when none of these holds. A check git cannot answer parks too: what lease cannot read, it keeps.

| Kept for | Read as |
|---|---|
| uncommitted or untracked files git does not ignore, untracked log files (`*.log`) aside | `git status --porcelain --untracked-files=all` |
| a stash | `refs/stash` |
| a rebase, merge, cherry-pick, revert or bisect in progress | the git dir |
| commits of HEAD or any local branch on no remote branch | `git rev-list <ref> --not --remotes <first commit checked out>` |
| a kept path that exists | each line of `WORKSPACE_KEEP` (and `keep=`): a path or glob relative to the checkout, or absolute inside it; `**` matches any number of folders. A line lease cannot read (outside the checkout, a bad pattern) parks too |
| anything in the lease's folder beside the checkout but log files and folders holding only logs or nothing | a sibling clone, a moved checkout, a `git worktree add ../x` |
| linked worktrees, files hidden from status (assume-unchanged, skip-worktree) | `git worktree list`, `git ls-files -v` |
| a stash or commits on no remote branch inside a submodule | each initialised submodule, recursively |
| a process whose working folder is inside | `lsof -d cwd` on macOS, `/proc/*/cwd` on Linux |

A checkout its owner removed, or emptied of all but logs, goes too. Log files go with the checkout, inside it or beside it, as soon as the owner reads ended twice, which may come before a parent's follow-up to a finished task (`docs/lease-t3.md`): list a log that must outlive the checkout in `WORKSPACE_KEEP`. On 11 Dec 2026 a checkout was parked for nothing but two passing test logs its owner wrote beside it. Ignored output (`node_modules`, build folders, renders) goes with the checkout unless kept: an owner whose ignored files matter adds them to `WORKSPACE_KEEP` (`echo 'out/takes' >> "$WORKSPACE_KEEP"`).

A checkout that holds any of them is **parked**: its whole folder moves to `<root>/parked/<repo>-<key>` with `PARKED` naming the lease and every reason, and the lease is deleted as usual. `lease doctor` prints one `fix workspace parked <path>: lease <id>: <why>; next: …` line per parked checkout until someone pushes or copies what matters and removes it. Lease never deletes a parked checkout.

Removal renames the folder into `<root>/.trash` first, so a crash never leaves half a checkout; the next start or removal finishes it.

## The root and Spotlight

The root is `[workspace] root` in the machine config, else `<lease root>/workspaces.noindex`. macOS Spotlight skips any folder whose name ends in `.noindex` (and folders whose name starts with a dot), with no root and no Search Privacy entry: measured on this Mac on 10 Dec 2026, a probe file in `plain/`, `x.noindex/` and `.hidden/` under an indexed folder was found by `mdfind` only in `plain/`. `mdutil` acts on whole volumes and needs root, and Search Privacy is a hand edit in System Settings, so neither is lease's.

`lease doctor` checks that Spotlight skips lease's root, the workspace root, and every folder in `[spotlight] check`, by asking the index for files changed there in the last day (`mdfind -onlyin <path> 'kMDItemFSContentChangeDate >= $time.today(-1)'`); reading the exclusion list itself needs root. Each folder indexed prints `fix spotlight <path>: indexes it: <n> files changed in the last day, such as <file>; next: …`: for lease's own folders, move them under a `.noindex` name; for the others, add them once in System Settings > Spotlight > Search Privacy.

## In a builder's brief

Replace `git clone <repo> <dir> && cd <dir>` with:

```
out="$(lease get workspace repo=<repo url> ref=<base branch>)" &&
  eval "$(printf '%s\n' "$out" | sed -nE 's/^(WORKSPACE|WORKSPACE_KEEP)=(.*)/export \1="\2"/p')" &&
  cd "${WORKSPACE:?lease get workspace failed}"
```

A refusal or a `waiting` exit (3, a first clone of a large repo) stops the line before `cd`; rerun it as the line `lease` printed says.

and, for output that must outlive the checkout and is not pushed (renders, takes), `echo '<path>' >> "$WORKSPACE_KEEP"`. Nothing to clean up at the end: settling the thread removes the checkout, or parks it if anything would be lost. An Agent-tool helper's lease ends with the helper: a helper making a checkout its parent will use passes `--for parent`.

## Checks

| Check | Command |
|---|---|
| The kind on real git: every ref form, a resume that keeps work, a crash-cut start made again, a failed start that leaves nothing, the reaping rule case by case, another lease's folder untouched, leftovers | `lease run -- go test ./kinds/workspace/` |
| Through the daemon: named after the repo, idle exit with checkouts ready, kept across a restart, an rm that parks an uncommitted file and removes a clean checkout | `lease run -- go test ./daemon -run TestAWorkspace` |
