# The Postgres provider (unit L5)

`kinds/pg` is the `pg` kind of `docs/design.md` §5.1. It gives one PostgreSQL cluster per lease, from the machine's packages, cloned from a content-keyed template cluster. Each cluster stops by `INT`, and after a `KILL` its SysV ids are reclaimed by verified identity. The core imports none of it. A `Template` step and its `Cloned` run joined the core for it (§2's data model). This note lists what L8 must hold to. `docs/design.md` §5.1 remains the source for every rule.

## Checks

| Check | Command |
|---|---|
| Params, refusals, keys and families, the store's one build per key, waiter takeover, bounded wait, GC and its tidying, `postmaster.pid` parsing (Linux CI runs them too) | `go test ./kinds/...` |
| The Mac's hard case, with real Homebrew 17: another cluster's set already holds a key in this cluster's range; the record skips it and a delete after a `KILL` leaves it | `LEASE_PG=1 go test ./kinds/pg -run TestSetsSkipAnotherClustersKey` (the Mac) |
| The `Template` step through the reducer, the journal and 10,000 seeds | `go test ./core/... ./journal/... ./world/... ./dst/...` |
| L5's check on this machine's packages, through the real reducer, executor, platform and the daemon's machine | `go run ./scripts/l5check` (the Mac); on Linux as a user service, as CI runs it |

`scripts/l5check` drives pg leases through `world.Executor` and runs every effect on the daemon's own machine (`daemon/machine`), with the real platform and the pg kind in its registry. It stands in only for the daemon's loop: it sends the requests, answers every owner unknown, and answers the listener check. It works under `-root` (default `~/.lx/l5`, short for socket paths), touches only clusters it starts, and removes every lease, cluster, template and folder it made. It runs seven legs:

1. **The riskiest assumption.** Two leases start at once beside a stray cluster. All three are `SIGKILL`ed and one is deleted. `ipcs` must show exactly that lease's ids gone and the others' kept.
2. `lease get pg major=17 extensions=vector` becomes ready, and `vector` answers.
3. `major=16` is refused as `unsatisfiable`.
4. A `SIGKILL` then a delete leaves none of the cluster's ids.
5. Four concurrent gets of one new key make one build, and the other three are served from it.
6. The store keeps the newest three templates per family, and a lease of an evicted template still serves.
7. Clones are timed at four template sizes below 321 MB, and each clone holds its rows.

## Measured on the Mac (1 Dec 2026, macOS 27.0, Homebrew 17.11 and pgvector 0.8.7, APFS, load 11 of 12 cores with other agents running)

| Leg | Result |
|---|---|
| Riskiest | Each cluster recorded 1 segment keyed by its `data/pg` inode and 7 sets keyed inode+1 to inode+7. After the three `SIGKILL`s, `rm` of one lease took 91 ms and removed exactly its 8 ids. The other lease's 8 and the stray's 8 stayed. Exact in all 3 runs |
| `get pg major=17 extensions=vector` | Ready in 733 ms, including the template's build; `vector` 0.8.7 answers, `max_connections` 100 |
| `major=16` | `unsatisfiable: pg major=16: this machine's packages give 17 and 18; next: lease get pg major=17`, with `[pg.bin]` holding 17 and 18. With 16 configured too, `major=16 extensions=vector` is refused the same way, since Homebrew's pgvector exists for 17 and 18 only |
| `SIGKILL` then delete | 8 ids at ready, 8 after the `SIGKILL`, 0 after the delete |
| One build per key | 1 build; 3 waiters served after 697 to 701 ms |
| GC | After 4 builds the family keeps the newest 3; a lease cloned from the evicted template answers `select 1` |
| Whole check | 296 ids made, all gone; the 120 ids of the machine's other clusters untouched; 17.8 s |
| Another cluster's set at inode+1 | Postgres skipped that key; the record holds the segment and the sets at inode+2 to inode+8, and `Reclaim` after a `KILL` removed those 8 and left the other set. With the creator check removed, the test fails: it records the other set |

Template clones, five per size after the build (`clonefile`, `cow`):

| Template | Rows | Build | Clone p50 (min to max) | `get` to ready p50 (min to max) |
|---|---|---|---|---|
| 38 MB | 0 | 0.90 s | 7.7 ms (7.2 to 8.1) | 76 ms (72 to 106) |
| 135 MB | 50,000 | 0.97 s | 7.5 ms (7.3 to 7.6) | 76 ms (71 to 82) |
| 232 MB | 100,000 | 1.29 s | 8.2 ms (7.5 to 8.6) | 81 ms (74 to 90) |
| 303 MB | 140,000 | 1.28 s | 8.4 ms (6.7 to 12.2) | 74 ms (68 to 86) |

The clone does not grow with size. `clonefile(2)` clones the whole folder tree in one call and shares every data block. E6's 2.20 s for 321 MB was `cp -c`, which clones file by file. The work happened: the last clone of each template counts every row of its `fill` table. So a new pg lease from a stored template is ready in about 75 ms, where §4.3 estimated 2.36 s. Its limiter is the postmaster's own start, not the clone (inferred from the flat clone times).

## For L8

- `pg.New(pg.Bins(cfg.PG.Bin), platform, logf)` is the kind, built in `cmd/lease/kinds.go`. `pg.Bins` is `[pg.bin]`, or every packaged major 16 to 18 the machine has when it names none. The kind probes each entry once, at its first `Lower`, with `pg.Probe(major, bin)`: `postgres --version`, and the extensions in the share folder that `initdb --show` names. Debian ships `pg_config` only in a dev package, so the probe doesn't use it.
- `(*pg.Kind).Lower(ctx, params, kind.Machine{…})` is the kind's `Lower`. Params are the recipe table as JSON values, or the CLI's `k=v` words as strings, with lists comma-separated. Both give the same `Ident` and plan. A refusal is a `*core.Refusal`: bad params as `refused` (exit 2), and what the packages cannot give as `unsatisfiable` (exit 6) with the nearest request that works as its `Next`; its `Error()` is the CLI's line after `lease: `. `Look` resolves a template run's `argv[0]` on the caller's `PATH` (I10). `Inputs` hashes the files its globs match in the checkout. Its exact fields are `major`, `extensions` and `max_connections`.
- `Machine.Family` names the recipe that asks, the same in every worktree of its repo: the repo's identity (its root commit, say) and `<recipe>.<alias>`, never a path. The recipe comes from the needing lease's frozen plan (`PlanSource.Recipe`), never from its name, so two leases of one recipe under different `name=`s share one family. It is "" for a bare `lease get pg`. A path would give each worktree its own family, whose templates no later publish would evict. The key holds no path either, so every worktree shares one template.
- The daemon runs a `StartStep` whose step is a `core.Template` of `Kind` "pg" through the kind's `StartTemplate`, bounded by `Within`: the store's `Start`, which first stops what a cut start left (`INT`), then clones, building on a miss. It returns the `Cloned` run, or a `kind.Failed`: `stop-failed` when those leftovers survive, `not-ready` otherwise. `StopStep` and `DeleteStep` of a template call `StopTemplate`: `INT` with `pg.StopGrace`, and nothing more; the clone goes with its Data folder.
- The postmaster's `Proc` carries `Kind` "pg". At its ready the daemon calls the kind's `AtReady(proc, leaseDir, pid)` with the spawned pid, and records its ids in `ProcUp.SysV`. It returns nil for any step but `postgres`, and an error if `postmaster.pid` names another pid. A recipe's proc named `postgres` has no `Kind`, so nothing is recorded for it.
- The postmaster's step carries its stop: `StopSignal` `INT` and `StopGrace` 60 s (`pg.StopGrace`). The daemon stops every proc by the signal and grace its step carries, so the postmaster gets `Kill(k, "postgres", "INT", 60 s)` at shed, restart and delete alike, and any other proc whose `stop_signal` is `INT` still waits the default 10 s. A pg plan frozen before steps carried `StopGrace` and `Kind` reads back with both set (`journal.pgBeforeKinds`, for one release), so a pg lease live across that upgrade keeps its 60 s and its at-ready record. The core issues each stop in a destructive reduction, which costs one fsync.
- At a `DeleteStep` of the postmaster, after the kill, the daemon calls the kind's `Reclaim(pid, ids)` with the run's last pid and its `SysV`, before the Data folder goes. After a clean `INT` stop every id is already gone and it removes nothing.
- `RemoveLease` kills the lease's members with `TERM`. A template build that a daemon crash cut, in a lease that is then deleted without a resume, gets this smart shutdown. Its client processes die by the same signal, so the postmaster stops and removes its own ids (inferred).
- `lease doctor` can list orphaned ids with `pg.ReclaimCluster`'s scan. That is not built.

## For E3 (eve's `lease` adapter)

- **Clusters use the `C.UTF-8` locale, not the machine's** (see Defaults and refusals below). eve's old per-repo `initdb` took the machine's locale (`en_US.UTF-8` or the like). Collation and sort order may therefore differ from eve's old clusters: `C` orders by code point, so `ORDER BY` on text puts upper case before lower case and accented letters after `z`, and `lower()`, `upper()` and `ILIKE` on non-ASCII letters follow the builtin provider. The gap is widest against glibc's locales on Linux; macOS's UTF-8 locales are reported to sort close to code point order already (not run). E1's parity harness, run at base and candidate, will show any test or seed that depends on it (inferred).

## Beyond the design's text

- **The store's state is the folder itself.** A published `<root>/tpl/<key>/` is a stored template, and whoever holds `<key>.lock` exclusively is the one builder. §2's `State.Templates` is not journaled. A dead builder releases its lock with its process, so the next waiter builds, and a daemon restart has nothing to reconcile. Waiters take the lock shared to clone, so the GC, which takes it exclusively and never blocks, skips a template being cloned.
- **Every publish tidies the store.** It removes what dead builders and evictions left for any key it can lock without waiting: build stages (`.stage-<key>-*`), trash, and the lock of a key never published. A stage goes only once its killed temporary postmaster's ids are reclaimed, found and verified the way `AtReady` finds them. A stage whose postmaster still runs, or whose ids could not be reclaimed, stays with the `postmaster.pid` that names them. A failed build's stage follows the same rule.
- **A clone is renamed into place whole.** It lands as `data/.clone-<n>` and is renamed to `data/pg`. So a `data/pg` that exists is always a complete clone of the lease's frozen key, and a template start keeps it (`Cloned` with an empty `Mode`). It is never cloned over, even when the journal lost the clone's record (nothing fsyncs it) or the lease was rebuilt from a `plan.json` written before it. Only `.clone-*` leftovers are removed. `data` must be a real folder of the lease, not a link.
- **`Cloned{}` with no key is a template start that a crash cut**, as `JobDone{}` is for a job. Its build may have left processes. So it is not up, a shed or a delete stops it first, and its restart is a destructive effect, synced first (I1). The simulation found that its first draft restarted over live leftovers without an fsync.
- **A set's identity includes its creator.** PostgreSQL sets its marker value 537 on each set's last semaphore, whose `sempid` is then the postmaster's. `AtReady` records a set only if that pid is its postmaster, and `Reclaim` removes it only if its key still names its id and that pid still matches. The design asks only that the user own it. Two clusters whose data folders were made at nearly the same moment have inodes a few apart, so their key ranges can overlap. Then a key in inode+1 to inode+7 can hold another live cluster's set. The scan runs upward from inode+1 and stops at the first absent key, because PostgreSQL skips a taken key and so leaves no gap below its last set.
- **The cluster lives in `data/pg`**, since `Clone` refuses an existing destination and the `Dir` step makes `data`.
- **Family is the recipe, the major and the bin folder.** A patch release or an edited recipe replaces its family's oldest template, so no family is orphaned. The key holds the version, the extensions' versions, user, password, databases, comment, the run as the recipe wrote it (argv, env and cwd inside the checkout), and the inputs' hash. `max_connections` is a runtime `-c` setting and is not part of the key. Nor is `ready_within`, which bounds the template step and changes no data, so a slower bound still shares its template.
- **Line 7's key is a `key_t` printed unsigned.** A key with bit 31 set prints as 20 digits, which is read back as the int32 PostgreSQL made it with.
- **Defaults and refusals.** `user` is `postgres`. `databases` defaults to `[user]`. `template0` and `template1` are refused, and so is `postgres` anywhere but first, since every cluster has them. A password with a line break is refused, since `initdb --pwfile` reads one line. With `template.db`, that database is the first: the run works on it, and the others are made from it. Clusters use `UTF8` with the `C` locale, and from 17 on the builtin `C.UTF-8` provider, so a template is the same on both machines. With a `password`, TCP logins use `scram-sha-256` and the socket trusts the user; without one, both trust.
- **`ready_within` bounds the template step**, its build with the recipe's run, its wait for another lease's build of the same key, or its clone: 1 to 3600 s (I16), default 600, refused outside that. A cold seed can pass 600 s under load (gtm's dev seed took 284 to 594 s at load 63 to 220, G1); the recipe's need asks for more, within its launcher's own `ready_within`. The postmaster keeps the default. The bound is in the lease's identity, as `max_connections` is, so a `get` that asks another one is a `conflict`, not the old lease with the old bound. Since leases of one key share its build, a lease that waits on a slow seed needs the bound the builder has.
- **`initdb` needs an absolute `argv[0]`.** It finds its `postgres` from `argv[0]`, and a bare name made it search `PATH`, where Homebrew's 16 came first.
- **Fixed in the core: a `cmd:` probe's templates were never expanded.** pg's `pg_isready` got `${dir.sock}` literally. `TestCmdProbeTemplatesExpanded` fails on `f638628`.
- **Fixed in CI: `go-sumtype` checked nothing.** gofmt rewrote `//go-sumtype:decl` inside a doc comment to `// go-sumtype:decl`, which go-sumtype ignores. Each decl now sits on its own line above its doc comment.

## Not built here

The ext4 clone times and the Linux leg of the check run on OVH: `go build -o /tmp/l5check ./scripts/l5check && systemd-run --user --pipe --wait -p WorkingDirectory=$PWD -E PATH=$PATH -E HOME=$HOME /tmp/l5check`. On Linux a killed cluster leaves 1 id. L8 builds `lease setup pg <major>`, the `[pg.bin]` config reader, the stat cache for template inputs and `lease doctor`'s orphan listing.
