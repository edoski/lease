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

**Errors** are one line, `lease: <code>: <cause>; next: <command>`: run the `next`. Exit 3 means still waiting (starting, shedding, behind a quiet run, or heavy work waiting for CPU): rerun the same command. Exit 5 means something outside lease answers on its port: `lease why <port>`.

**Heavy work** (renders, encodes, batch builds: CPU-heavy, result independent of timing): `lease run --heavy -- <cmd>`. As many run at once as the machine has free CPU for; a kind of work lease has not seen runs alone once while lease learns its use. Add `--work NAME` when the command line does not say what the work is, such as a generic launcher.

**Timing work** (timings, benchmarks, frame-paced recordings: the result depends on an idle machine): `lease run --quiet -- <cmd>`, and only then. It waits until no other lease work runs, heavy work included, and keeps new work waiting until it ends. Light commands take neither flag. Heavy and quiet calls can wait minutes: use `run_in_background` and `--max 3600`.

**Killing.** Before `kill`, `pkill` or `killall` on a process you did not start, run `lease why <pid>`: a leased process belongs to its owner, and the kill guard refuses a kill that would hit another thread's lease.
