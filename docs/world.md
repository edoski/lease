# The journal and the executor (unit L2)

`journal` is the redo log of `docs/design.md` §3 (Storage). `world` executes the core's effects: it journals, fsyncs before a destructive effect or a new driver object (I1), runs each lease's queues, writes `plan.json`, and rebuilds the state at start (L2). The DST now drives the real executor over a fake disk and machine. This note is what the platforms (L3, L4), the kinds (L5, L6) and the daemon (L8) must hold to; `docs/core.md` stays the core's contract.

## Checks

| Check | Command |
|---|---|
| A log cut at every byte replays to its last valid record; a flipped byte stops replay before its record; every field of every record shape round-trips; `journal/testdata/v2.journal` (every record and variant, regenerated only by `go test ./journal -run TestV2Fixture -update`) decodes to its values and re-encodes to its bytes; `journal/testdata/v1.journal`, never regenerated, reads through the v1 converter to v2's values and `Open` rewrites it in v2 | `go test ./journal/...` |
| 2,000 seeds over the real executor, with daemon crashes mid-write, before an fsync and before any effect, and machine crashes (unsynced bytes lost, every process dead) | `go test ./dst/ -run TestSeeds -v` (prints what it exercised) |
| fsyncs per verb, zero for a ready `get` | `go test ./dst/ -run TestFsyncsPerVerb -v` |
| Reconcile, `plan.json` and the executor's write order | `go test ./world/...` |
| fsync p50 and p99 on this machine's disk, through the real journal | `go run ./scripts/fsyncbench -dir <folder on the disk> -n 1000 -runs 3` |

## Storage

- One file, `<root>/journal`: the header `lease-journal/2`, then frames of `length u32 | CRC-32C u32 | JSON record`. A record is a lease's or call's whole state after a transition, or a tombstone. Every sealed interface is a union tagged by variant; `OwnerURI` travels as its string. A word is a string while it is text alone, else an array of strings and `{"ref": "port.web"}` parts. The journal's own wire structs carry explicit `json` tags; a core type inside a record travels under its Go field names, so renaming one changes the format, which the fixture catches.
- One reduction is one `write`, then at most one fsync, before anything it returned runs. A compaction, when due, comes after its effects are handed on. So a crash mid-write loses only records whose effects never started.
- `journal.Open` replays, truncates a torn tail, and compacts at start once the log passes 1 MiB and four times its live records (write, fsync, rename, fsync the folder). The log it returns keeps each live lease's and call's last record, and compacts by the same rule while the daemon runs: the executor calls `Log.CompactIfDue` once a reduction's effects are handed on, so no reply waits on the rewrite. Open's own compaction is the same rewrite, from the same records. A rewrite that fails before its rename changes nothing, is logged, and is tried again a MiB later; one that fails after it stops the daemon, whose next start replays the rewritten file. Before this, a daemon up since 02:20 on 5 Dec held a 291 MB log of 321 KB of live state (21,545 records, about 35 KiB each), which took 3.2 s to replay (measured on a copy). Tests: `go test ./journal -run TestRunningLogCompacts` (the file stays under 2 MiB over 8 MiB of appends, and what Open replayed survives the rewrite), `go test ./world -run TestExecutorCompactsAfterTheReply`. A whole, checksummed record that does not decode is `ErrFormat`, like a foreign header: a newer release wrote it, so the daemon refuses to start rather than drop it and everything after it. A torn tail is what a crash leaves: a record cut short, one failing its checksum, or an empty one. No record is empty, and ext4 after a hard reboot can leave the tail as zeros, which read as a record of length 0 whose checksum, the empty payload's, is 0 (4 Dec 2026, OVH: the daemon refused that journal at every start until a builder cut it by hand). A header cut short, or followed by zeros before it is whole, is an empty journal. `Open` copies the torn bytes to `journal.torn-<time>` beside the journal, fsynced, before it truncates; a copy that fails (a full disk) is removed and stops nothing. `Log.Torn` names the byte, the count and the copy, or why none was kept: the daemon logs it, and `ls --all` and `doctor` show it while that activation lives. A record naming a field this release lacks does not decode either, so a release that adds a field makes it `omitempty`: records that do not use it stay readable by the release before. The header's major picks the record decoder (`readers` in `journal/log.go`); a release that changes a record's shape keeps the previous major there with a converter, and `Open` rewrites such a log in the new major before it appends. Major 1's converter (`decodeV1`) turns its sentinels into v2's variants: `Starting{len(Steps)}` into `Checking`, `Shedding{len(Steps)}` into `SheddingAdded`, `Deleting{-1}` into `Removing`, and a run with no key or handle (`Cloned{}`, a running `ObjectUp{}`, `JobDone{}`, `ProcDown{}`) into `Lost`; and it parses the plan's words, which v1 wrote as strings with `${…}`, into references (the caller's login and a client's procs stay text).
- `<root>/<key>/plan.json` is the journal's header and the lease's record, at create and at each shed, written by rename, without fsync. `journal.DecodeLease` reads it through its header's major; one with no header is major 1's, read through its converter, and `Recover` rewrites it in this major at start. The executor writes it after the record and before any effect of the lease, so anything a lease marks has a plan.
- A ready `get` pays zero fsyncs; `os.File.Sync` is `fsync(2)` on Linux and `F_FULLFSYNC` on darwin.

## The executor (for L8)

- `world.New(log, plans, machine, observer)`, then `Recover(leases, calls, scan)` with what `journal.Open` returned, then `Deliver(input)` for every request, answer, exit and expiry. It is single-threaded: the daemon calls it from one goroutine, and each `done` callback must run there too (post it back to the loop from the effect's goroutine; an effect run inline, as `CheckListeners`, calls it directly, since the loop never posts to its own bounded queue).
- `Machine.Run(job, done)` gets every effect that is not a record, a reply or an owner batch, and answers it with exactly one completion. The executor asks `core.Stale` before starting a queued effect and reduces `Dropped` itself. A second answer stops the executor. `StartAdded`, like `StartStep`, stops what already carries its mark before it spawns: a client retrying a spawn after a crash must not get a second copy.
- An error from `Deliver` or `Recover` means a record did not reach the file: exit, and let the next start replay.
- `Idle(lease)` says nothing of the lease is queued or running, for the idle exit. `Observer` is four optional funcs: each reduction, its execution, each queued job and the recovery, for logs and the simulation's checks; a nil one is a step nobody watches.

## The reconcile pass (for L3, L4, L6, L8)

`world.Reconcile` makes journal and world agree before `core.Recover` runs. It needs a `Scan`:

- `Same(handle)`: `Platform.Same`.
- `Leftovers()`: every lease key that a folder, a live marked process or a running labelled object names, with the steps whose mark a live process or running object carries; and every call id that a live process's mark names. `world.Dirs.Folders()` gives the folders; the platform adds members by `TMPDIR` mark, the drivers their `List`.
- `ReadPlan(key)`: `world.Dirs.ReadPlan`.

What it does: a live lease's or call's marked things are adopted by `core.Recover` through the observed handles. A recorded lease also takes in what the scan saw: an added proc whose start was lost in a crash but which runs becomes one the next shed stops, and an object recorded running that no longer runs (a power loss) is started again at the next use. So `Leftovers` must list every running labelled object, or the next use restarts the ones it left out. A call with no record but a carried mark is rebuilt from its id (`<pid>@<startUs>`), so its leftovers stop once its CLI is gone. A lease with no record is rebuilt from `plan.json` as shed: its running steps are stopped first, hooks first, and it is deleted only after the two-step rule reads its owner Ended. It drops holds and needs naming nothing, and a port another record claims. A key with neither record nor plan is a stray: reported in `Recovery.Strays`, and kept for `lease doctor` unless it holds no file at all and no live process or running object carries its mark (`Recovery.Carried`), which the daemon removes at its start (on 6 Dec 2026 two such folders of empty folders sat on OVH until a hand removed them).

## Measured

fsyncs per verb, over the real executor and the race recipe (`TestFsyncsPerVerb`):

| Verb | fsyncs |
|---|---|
| `get`, new lease (dirs, ports, a launcher, procs) | 0 |
| `get`, ready | 0 |
| `get <id>` by another owner, ready | 0 |
| `exec`, the whole call | 0 |
| `run <id>`, the whole call | 0 |
| `get`, new lease with a container need (a new driver object) | 1 |
| `stop`, the shed | 4 |
| `get`, resume from shed (two procs restart over their stopped runs) | 2 |
| `rm` | 7 |
| the owner settles: shed, then delete at the confirm (a need's child goes with its parent) | 5 |

Journal append plus fsync, measured (benchmark-checklist applied: limiter is the device flush, load recorded, three runs each):

| Disk | Tool | p50 | p99 | Load |
|---|---|---|---|---|
| Mac, APFS, internal SSD | `scripts/fsyncbench`, eve's 3,118-byte record, 3 × 1,000 | 4.20–4.22 ms | 8.3–11.4 ms (one run 5 of 1,000 over 20 ms, max 173 ms) | 17.5–20.7 of 12 cores, other agents |
| Mac, APFS, append without fsync | same | 0.024–0.025 ms | 0.06–0.08 ms | same |
| OVH, ext4 on RAID0 over two Samsung PM9A1 NVMe, volatile write cache | E4's append mode, 200 bytes, 3 × 1,000 (`docs/research/proofs/ovh-L2-L4.md`, branch `ovh-l2-l4-proofs`) | 4.19–4.22 ms | 5.3–8.3 ms | 3.9–5.1 of 24 |

On both disks one fsync costs about 4.2 ms at p50, so the design's rule holds unchanged: none on a ready `get`, one per destructive reduction.

## Found and fixed in the core

`core.Recover` marked the step whose start was in flight as one that ran, but not a plain job's input rerun, which already holds a live `JobDone`. A crash during a shed that waited on that rerun let the shed pass the job while it still ran (DST seed 6176 over the real executor; `TestRestartStopsAnInFlightRerunBeforeTheShed` fails on `ad7a09c`). `lost()` now marks that result not current, so the restart stops it first.

## Not built here

The daemon loop, its goroutines and the real `Scan` composed from the platform and drivers (L8 with L3, L4, L6). A mid-log corruption truncates everything after it, as the design's replay rule says; the processes of leases whose records are lost come back through `plan.json`, but a call's holds and ports after the corruption do not. `plan.json` is not fsynced, so after a power loss a folder may be left without one, a stray for `lease doctor`. The DST keeps `plan.json` through a machine crash.
