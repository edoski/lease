# The core and its simulation (unit L1)

`core` is the pure reducer of `docs/design.md` §2 and §3. `dst` drives it with a seeded schedule against a fake world. This note is what the executor (L2), the drivers (L6) and the owner source (L7) must hold to; the design stays the source of every rule.

## Checks

| Check | Command |
|---|---|
| 10,000 seeds, the teardown-race and misread schedules, recipe tests | `go test ./core/... ./dst/...` (`DST_SEEDS`, `DST_FROM`; `DST_SEED=<n>` reruns one with its trace) |
| Each guard of I1 to I16 removed fails a seed on its own invariant | `go run ./scripts/guards` (`-only I5`) |
| `core` imports no I/O package | `TestCoreImportsNoIO` |
| Every switch over a sealed interface is exhaustive | `go tool go-sumtype ./core/ ./dst/` |

A guard is an `if` in `core/` tagged `// guard:I<n>`; a new guard gets a tag and a seed that fails without it.

## The executor's contract (L2)

- `core.Reduce(s, in)` returns effects in order: call records, then per lease its record followed by its effects, then tombstones, `StopCall`s, replies, and at most one `AskOwners`. Append records in that order; when one says `Sync`, fsync before running anything after it.
- `core.QueueOf(e)` names where an effect runs: a lease's step queue, its client queue, or nowhere (run at once). Each queue runs in order, one effect at a time. A launcher's start waits on its own `spawn`, so client effects (`StartAdded`, a release's `StopAdded`) never wait behind a step.
- Each queued effect is answered by exactly one input: `StartStep` by `Started` or `StartFailed`, `StopStep` by `Stopped`, `DeleteStep` and `RemoveLease` by `Deleted` (index -1), `Lower` by `Lowered`, `CheckListeners` by `Checked`, `StartAdded` by `AddedUp` or `AddedFailed`, `StopAdded` by `AddedStopped`, `StartExec` by `ExecStarted`, `StopCall` by `CallStopped`.
- Before starting an effect, ask `core.Stale(s, e)`; if true, don't run it and answer `Dropped{e}`. A started effect is never cut short.
- `StartStep` is idempotent: it stops the step's members first (its stop hook first when `Hook`), except a converging launcher with `Restart`, which reruns over them. Every start is bounded by `Within` plus the hook; past it, stop the step's members and answer `StartFailed{not-ready}`. `StartExec` is idempotent by its mark. `StopStep` stops by mark, so it also covers what a start lost in a crash left.
- `RemoveLease` kills every member of the lease, destroys every object labelled with it, reclaims the SysV ids its runs recorded and removes `<root>/<key>` without following links.
- A daemon start replays the last record per lease and call (tombstones remove) and calls `core.Recover(leases, calls, Observed{Alive, CLIs})`, then runs what it returns. A call's record lasts until its `CallStopped`.
- The CLI watch delivers `End` for any call whose CLI exits, including one already dead when its `Open` arrives.
- Requests carry `Now`; `--max` is the executor's timer, answered by `Expired`.

## For drivers and platforms (L3, L4, L6)

Destroy only through the core's identity rules: `ProcHandle.Same`, `DirMade.Same`, `core.Labelled` with `core.MarkLabel`. Marks are `core.TmpDir` and `core.CallTmpDir`. A kind's `Lower` returns a `FrozenPlan` and the asked exact fields (`core.AskedOf`) in `Lowered`; the core refuses a mismatch (I9).

## For owner sources (L7)

`AskOwners{Batch, Owners, Fresh, Outside}` is answered by `Answers{Batch, Got}`. An owner left out of `Got` is unknown. With `Fresh`, answer from the durable record, never a cache, and set `Answer.Fresh`. Answer `Ended` only when irreversible.

## Beyond the design's text

- A request from an owner voids an Ended read of it, stored or in a batch already in flight: a reopened owner's new lease would otherwise be shed before the batch its own request triggers (found by the teardown schedule, stage 12).
- `Starting{len(Steps)}` is the listener check (I8) in flight; `Deleting{-1}` is the folder's removal in flight; `Shedding{len(Steps)}` is the added procs' stops in flight.
- A shed and a failed start's cleanup walk the same way: the highest step that may still run stops next, added procs first. A step the core stopped is marked (`ExitInfo.ByLease`, a launcher back to `NotYet`), so the walk needs no cursor and also covers steps above one that was starting, as in an input rerun. `Shedding{Next}` names the stop in flight. `Failed` waits for its cleanup before a use or a shed goes on.
- `Recover` records the step whose start was in flight as one that ran, so its leftovers are stopped, or restarted with the step's hook; a plain job's input rerun in flight keeps its old result, marked not current (found by L2's simulation).
- An input rerun is a restart of the job (its hook or convergence included); when its result changes, every later step restarts. A rerun dropped as stale leaves the lease as it was.
- `lease stop` is refused while anything holds the lease (§8, F12), like `lease rm`.
- The design's "`Shed{b}`, the epoch moved → `Shed{0}`" needs no code: every epoch move in `Shed` is a use, which resumes the lease, or a hold dropped, which only lowers want.
- A child of a need is the lease `<parent>.<alias>` of the same owner, held by the parent. The parent's delete commit deletes it when nothing else holds it, for a need step as for a client's need (found by E3: test-db's child stayed ready 39 minutes after its parent's `rm`).
- A client-spawned proc found dead at a daemon start marks the launchers stale, as its exit does, so the next use reruns them and they spawn it again (found by E3's review: the get answered ready without it).
- A daemon start holds every lease an open call's record uses: a crash may keep the call's record, written first, and lose the lease's hold, and the lease would shed under the call's command (found by the simulation, seed 7962).
- `stop` and `rm` are refused only while a holder still wants the lease: a hold by an owner read Ended, or by a call or lease that is gone, holds nothing.
- The exit of an added proc whose release waits on its stop is the one the release asked for: the lease stays as it is (found by E3: eve's `restart web` degraded the lease 1 time in 2, and the next `get` reran the launcher).

## Not built here

`pid:` owners (§2.3; today they read as unknown, so they never end); the port move with `WARN` when a foreign process took a shed lease's port (E3); template-build arbitration (L5, in its store). After a restart the quiet queue keeps held grants first, then waiting calls in call-id order, not arrival order. L8 built the client API's `need`, `--for` and an owner's ancestors' rights (in the daemon, through the owner source), and `ls`, `why` and `logs`, which read state and need no reducer input (`docs/cli.md`).

## Added by L8

- `ClientNeed`: a client's need is lowered like a need step's (`Lower` and `Lowered` carry `Added` and the client's `Req`) on the lease's client queue, so a launcher waiting on its own `need` is not queued behind itself. Its child is `<lease>.<name>`, held by the lease. The client's `release`, and the lease's delete, delete the child when nothing else holds it: an explicit removal, like `rm`, the one other edge into `Deleting` beside I5's two reads.
- `Busy`: band ports a foreign process listens on; a claim skips them. Not journaled.
- `FrozenPlan.Env` (the recipe's env, for an exec's command) and `FrozenPlan.Login` (the caller's login variables at get, right after `PATH` in every step's environment).
- A failed listener check of a `Ready` lease marks its launchers down, so the next use reruns them (hook first when they do not converge).
- A call rebuilt from its mark takes up its owner and exec when its CLI re-attaches.
