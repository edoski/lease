# The core and its simulation (unit L1)

`core` is the pure reducer of `docs/design.md` §2 and §3. `dst` drives it with a seeded schedule against a fake world. This note is what the executor (L2), the drivers (L6) and the owner source (L7) must hold to; the design stays the source of every rule.

## Checks

| Check | Command |
|---|---|
| 10,000 seeds, the teardown-race and misread schedules, recipe tests | `go test ./core/... ./dst/...` (`DST_SEEDS`, `DST_FROM`; `DST_SEED=<n>` reruns one with its trace) |
| Each guard of I1 to I16 removed fails a seed | `go run ./scripts/guards` (`-only I5`) |
| `core` imports no I/O package | `TestCoreImportsNoIO` |
| Every switch over a sealed interface is exhaustive | `go tool go-sumtype ./core/ ./dst/` |

A guard is an `if` in `core/` tagged `// guard:I<n>`; a new guard gets a tag and a seed that fails without it.

## The executor's contract (L2)

- `core.Reduce(s, in)` returns effects in order: call records, then per lease its record followed by its effects, then tombstones, `StopCall`s, replies, and at most one `AskOwners`. Append records in that order; when one says `Sync`, fsync before running anything after it.
- Effects of one lease (`core.LeaseOf`) run in order, one at a time, and each is answered by exactly one input: `StartStep` by `Started` or `StartFailed`, `StopStep` by `Stopped`, `DeleteStep` and `RemoveLease` by `Deleted` (index -1), `Lower` by `Lowered`, `CheckListeners` by `Checked`, `StartAdded` by `AddedUp` or `AddedFailed`, `StopAdded` by `AddedStopped`, `StartExec` by `ExecStarted`, `StopCall` by `CallStopped`.
- Before starting an effect, ask `core.Stale(s, e)`; if true, don't run it and answer `Dropped{e}`. A started effect is never cut short.
- `StartStep` is idempotent: it stops the step's members first (its stop hook first when `Hook`), except a converging launcher with `Restart`, which reruns over them. Every start is bounded by `Within` plus the hook; past it, stop the step's members and answer `StartFailed{not-ready}`. `StartExec` is idempotent by its mark.
- `RemoveLease` kills every member of the lease, destroys every object labelled with it, reclaims the SysV ids its runs recorded and removes `<root>/<key>` without following links.
- A daemon start replays the last record per lease and call (tombstones remove) and calls `core.Recover(leases, calls, Observed{Alive, CLIs})`, then runs what it returns. A call's record lasts until its `CallStopped`.
- The CLI watch delivers `End` for any call whose CLI exits, including one already dead when its `Open` arrives.
- Requests carry `Now`; `--max` is the executor's timer, answered by `Expired`.

## For drivers and platforms (L3, L4, L6)

Destroy only through the core's identity rules: `ProcHandle.Same`, `DirMade.Same`, `core.Labelled` with `core.MarkLabel`. Marks are `core.TmpDir` and `core.CallTmpDir`. A kind's `Lower` returns a `FrozenPlan` and the asked exact fields (`core.AskedOf`) in `Lowered`; the core refuses a mismatch (I9).

## For owner sources (L7)

`AskOwners{Batch, Owners, Fresh, Outside}` is answered by `Answers{Batch, Got}`. An owner left out of `Got` is unknown. With `Fresh`, answer from the durable record, never a cache, and set `Answer.Fresh`. Answer `Ended` only when irreversible.

## Beyond the design's text

- A request from an owner voids a stale Ended read of it: a reopened owner's new lease would otherwise be shed before the batch its own request triggers (found by the teardown schedule, stage 12).
- `Starting{len(Steps)}` is the listener check (I8) in flight; `Deleting{-1}` is the folder's removal in flight.
- `Failed` keeps no cursor: its cleanup stops the highest running step, and a use or a shed waits until nothing runs.
- The design's "`Shed{b}`, the epoch moved → `Shed{0}`" needs no code: every epoch move in `Shed` is a use, which resumes the lease, or a hold dropped, which only lowers want.
- A child of a need is the lease `<parent>.<alias>` of the same owner, held by the parent.

## Not built here

The port move with `WARN` when a foreign process took a shed lease's port (E3), template-build arbitration (L5), `--for` and rights beyond the owner (L7, L8), and `ls`, `why` and `logs`, which read state and need no reducer input.
