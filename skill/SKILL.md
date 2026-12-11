---
name: lease
description: Get ports, Postgres, containers and dev sandboxes on this machine through `lease`, never by hand. Use before starting any database, dev server, sandbox, container or test stack, before picking a port, and before killing a process you did not start.
---

# lease

`lease` grants this machine's ports, processes, Postgres clusters and containers to your thread and frees them when the thread settles. Never start Postgres, Docker, Colima, a dev server or a sandbox yourself, never choose a port, and never tear anything down at the end: settling the thread does that.

**One command's needs: `lease run` first.** It makes the resource, runs your command with its exports in the environment, and deletes it after.

- `lease run test-db -- node --test …` runs on a cluster of its own; a second run never shares it.
- `lease run --ports WEB -- pnpm e2e` gives the command a free port as `$WEB` and its own `TMPDIR`.
- `lease run sandbox name=sandbox -- pnpm playwright test …` runs against your existing `sandbox` lease.

**What must outlive a command: `lease get`.** It waits until ready and prints `KEY=VALUE` lines, `LEASE=<id>` first. Rerunning it returns the same lease at once; `name=sandbox2` makes a second one. A helper's lease ends with the helper; `--for parent` (or `root`) gives it to the thread instead.

- `lease exec <lease> -- <cmd>` runs a runtime's own verbs inside the lease, such as `pnpm -s sandbox scenario …`.
- `lease ls` lists your leases; `lease why <lease|pid|port|path>` says who owns something and why it is in its state.
- `lease logs <lease> [step]` reads a failed step's output; `lease stop <lease>` sheds it (the next use resumes it); `lease rm <lease>` deletes it.

**Your owner is your thread**, which lease reads from `T3CODE_THREAD_ID`. Set `LEASE_OWNER` only to `t3:thread/$T3CODE_THREAD_ID`, or the stamper's helper form: a `get` as any other owner, such as `builder:x`, is refused, since nothing would ever end its lease.

**Recipes** are each repo's `lease.toml`, read from your checkout's root. A checkout with no `lease.toml` answers `no-recipe`: use that repo's own tooling, as its `next` says.

| Repo | Recipe | Use |
|---|---|---|
| eve | `sandbox` | `lease get sandbox --pg --api --seed`; exports `WEB`, `SERVER` |
| eve | `practice` | `lease get practice`; exports `DOOR` |
| eve | `test-db`, `comments-db` | `lease run test-db -- …`; exports CI's database URLs |
| gtm | `sandbox` | `lease get sandbox --web`; exports `SERVER`, `API`, `WEB` |
| gtm | `workos` | WorkOS sign-in on port 5173, one per machine |
| gtm | `gate-db` | `lease run gate-db -- pnpm verify` |

Without a recipe, ask for a kind: `lease get pg major=17 extensions=vector` prints `url.postgres=…`, and `lease run pg major=17 -- sh -c 'psql "$(printenv url.postgres)"'` gets it in the command's environment. Containers are `lease get container image=redis:7`. You get exactly what you ask for or a refusal, never a substitute.

**A checkout of a repo: `lease get workspace repo=<url> ref=<branch>`, never `git clone`.** It prints `WORKSPACE=<checkout>` and `WORKSPACE_KEEP=<file>`; work in `$WORKSPACE`. When your thread settles, lease removes it, or parks it whole when that would lose anything: uncommitted or untracked files (not logs: keep one in `$WORKSPACE_KEEP`), a stash, commits on no remote branch, or a path listed in `$WORKSPACE_KEEP` (add ignored output you must keep, such as renders: `echo out/takes >> "$WORKSPACE_KEEP"`). It is named after the repo; a second checkout of one repo takes `name=`. Its root ends in `.noindex`, so Spotlight skips it. `docs/workspace.md` in lease's repo has the rule.

**Errors** are one line, `lease: <code>: <cause>; next: <command>`: run the `next`. Exit 3 means still waiting (starting, shedding, behind a quiet run, or the machine's memory below its floor): rerun the same command. Exit 5 means something outside lease answers on its port: `lease why <port>`.

**Builds, test suites, renders and other long work run plain**: `lease run -- <cmd>`, never `--quiet`. They start at once, however busy the machine is; beside a quiet run they start at once while their recorded use fits in the cores it leaves, and otherwise wait until it ends, at most 30 minutes. A wait with no `--max` lasts 30 minutes, or until the quiet run keeping it back ends, and at 10 s prints `lease: waiting 10s: …` naming what it waits on: if your tool call would time out first, use `run_in_background`. An explicit `--max` ends the wait sooner with exit 3 and `waiting: quiet: pid <n> (<cmd>), by <owner>, holds 3 of 12 cores for <dur>, …` (or `holds the machine`): rerun with `run_in_background` and `--max 3600`. When the machine's memory is below its floor, or the memory your command peaked at last time does not fit beside what running work is still expected to take, a new run waits until memory frees and exits 3 with `waiting: memory: …` at its `--max`: rerun with `run_in_background` and `--max 3600`. Runs inside a running `lease run` never wait on it. Only once a quiet run has waited 30 minutes does the machine drain for it: new plain runs then wait until its run ends, up to an hour, and exit 3 with `waiting: draining for quiet`; rerun with `run_in_background` and `--max 3600`. A hook refuses a heavy command outside `lease run`, and any line that sets `LEASE_ROOT`, and names the fixed line: run that. Only a truly light line (it only asks, compiles one file) takes a trailing `# lease:light <reason>`.

**A command with no thread** (sent over plain `ssh`, which forwards no environment, or from a hook): run it as `lease run -- <cmd>` and set no `LEASE_OWNER`. What it gets is the run's and goes after the run ends. Never make up an owner name such as `builder:<name>`: no source answers it, so nothing ever removes what it holds.

**Another machine may run it.** A command your checkout's `lease.toml` declares in `[place]` (a test suite, a gate) may run on another of your machines that runs it sooner now, and so does a heavy command the machine's config names, such as `node --test` or `pnpm gate`: one that used two cores or more when it last ran goes to the other machine when that one has room. `lease run` says where and why first (`lease: place: <machine>: here has no free core (6.1 over) for its 9.2 (load 18.1/12); …`), streams its output and exit code as if here, from the same folder, and brings back what the entry fetches. It runs with that machine's environment, not your shell's variables, so a run that needs a variable you set stays here with `--place here`. `--place here` keeps it here, for a same-machine A/B; `--place <machine>` asks for one. Timing runs, runs with leases or ports, and commands neither declares always run here.

**One at a time where your repo names a slot**: `lease run --slot <name> -- <cmd>` runs the command once it holds that slot, one run per machine unless the machine's config says more, in the order runs asked. Use it only where your repo's docs name the slot for that command, never to serialise ordinary work. The slot frees when the run exits or your thread settles. Waiting past `--max` exits 3 with `waiting: slot <name>: <n> ahead; held by pid <n> (<cmd>), by <owner> for <dur>`: rerun with `run_in_background` and `--max 3600`. `lease ls --all` shows each slot's holder and queue.

**Timing measurements only** (timings, benchmarks, frame-paced recordings: the result depends on an idle machine): `lease run --quiet -- <cmd>`. It keeps the cores its command used when it last ran, plus one, for at most 30 minutes: plain runs that fit in what is left start beside it, and the rest wait until it ends. A command lease has never seen run keeps the whole machine. Add `--alone` when the result needs every core (a parallel benchmark, or a timing you compare with one taken on an idle machine): it waits until no other lease work runs and keeps the machine. A `WARN=quiet …` at exit means the timing was disturbed or ran past that; `disturbed by other work` means processes outside your run and its leases (lease's or not) kept at least a core busy on average, which lease never stops: report the timing as disturbed, or measure again. After 30 minutes of waiting the machine drains for it; if that does not empty it in another 30, it exits 3 naming what still runs. Use `run_in_background` and `--max 3600`; its waiting line names what it waits behind (pid, command, owner, age), and `lease why <pid>` shows all of it. A server or other long run there will not end soon: ask its owner, or measure plain and say so. Quiet needs your thread's owner: a run with no owner, such as a hook's, is refused `--quiet` and runs plain. Add `--urgent "<why>"` only when a production problem or a user blocked right now waits on the timing, never for an ordinary build, render or benchmark.

**Killing.** Before `kill`, `pkill` or `killall` on a process you did not start, run `lease why <pid>`: a leased process belongs to its owner, and the kill guard refuses a kill that would hit another thread's lease.
