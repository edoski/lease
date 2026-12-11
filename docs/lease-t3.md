# lease-t3, the T3 owner source (unit L7)

`lease-t3` answers `lease-owner/1` (`docs/design.md` §5.3) for T3 Code's owners. It is its own binary (`cmd/lease-t3`), outside the core: `owner/` holds the protocol, its envelope (`Request`, `Response`, `Notification`, and `Incoming`, a line the daemon reads) and method names used on both sides, `t3/` the owner source (the reader and the classifier), `t3/hooks` the Claude Code hooks (the stamper, the kill guard and the heavy guard), and `t3/install` the installer. This note is what the CLI and daemon (L8) and the skill (L9) must hold to.

## Checks

| Check | Command |
|---|---|
| Unit tests: phases from a fixture built from T3's own `CREATE` statements, every altered schema `unknown`, the protocol, the hooks on real processes, the heavy guard on the past misses, the installer on scratch configs | `lease run -- go test ./owner/ ./t3/... ./cmd/lease-t3/` |
| The heavy guard over the last week's transcripts | `go run ./scripts/heavycheck` |
| On a machine with T3: the replay of T3's history, the live projection through the batch path, altered schemas on real rows, batch read time | `go run ./scripts/t3check` (`--db PATH`) |
| One owner by hand | `lease-t3 phase t3:thread/<id>[/agent/<agent-id>]` |

## What it reads: the pin

T3's state database, `$T3CODE_HOME/userdata/statev2.sqlite` (`~/.t3`), opened read-only (`mode=ro`, `query_only`), one read transaction per batch, no cache. The pin is every column it reads, with its type, plus the thread projection's own version:

| Table | Columns |
|---|---|
| `orchestration_v2_projection_threads` | `thread_id`, `title`, `deleted_at`, `payload_json` (`$.settledOverride`, `$.lineage.parentThreadId`) |
| `orchestration_v2_projection_subagents` | `thread_id`, `status`, `payload_json` (`$.nativeTaskRef.nativeId`) |
| `orchestration_v2_projection_runs` | `thread_id`, `status` |
| `orchestration_v2_projection_metadata` | `thread-projections` at `schema_version` 2 |

Any column missing or retyped, or another projection version, answers `unknown` for every owner. A value outside the pin's domains answers `unknown` for that owner: `settledOverride` other than null, `"settled"` or `"active"`, or a missing key; a subagent status other than `running`, `completed`, `failed`, `cancelled`, `interrupted`; a run status (NULL included) other than `queued`, `preparing`, `starting`, `running`, `waiting` (in flight: T3's own set, from its run recovery index) or `completed`, `failed`, `cancelled`, `interrupted`, `rolled_back`. Columns T3 adds elsewhere do not move the pin.

## Answers

| Owner | Record | Phase |
|---|---|---|
| `t3:thread/<id>` | a run in flight, whatever the rows below say | active |
| | a run whose status is outside the pin | unknown |
| | `deleted_at` set (T3 deletes softly and keeps the row) | ended |
| | `settledOverride` `"settled"` | ended |
| | `settledOverride` null (never settled) or `"active"` (reopened) | active |
| | no row | unknown |
| `t3:thread/<id>/agent/<agent-id>` | its thread ended or unknown | the thread's phase |
| | its subagent row `running` | active |
| | its row `completed`, `failed`, `cancelled` or `interrupted` | ended |
| | no row yet | active |
| anything else, or T3's database missing | | unknown |

A helper's `<agent-id>` is Claude Code's agent id: the hook input's `agent_id`, the Agent tool's returned id and the row's `nativeTaskRef.nativeId` are one value (measured on this thread's own helper). The helper's record is its `orchestration_v2_projection_subagents` row, which replaced the parent's `pendingBackgroundTasks` that lane C read, and is covered by the same `thread-projections` version (the only projection T3 versions). Archiving is not read (§5.3). Every answer read from the record carries `fresh: true`; an unknown one carries `fresh: false`.

Both ended answers can come back: a settled thread can be reopened, and a resumed subagent runs again (one case in T3's history). A run in flight keeps a thread active even when it is settled or deleted, so a thread that works never reads ended. A parent's follow-up to a settled child unsettles it first: no run in T3's log starts in a thread that reads ended (`t3check`, 2 Dec 2026). The run rule holds the line should T3 ever start one without. Either then reads active again: a lease shed meanwhile resumes at its next use, and a request from the owner voids an Ended read already held (`docs/core.md`). The confirm a delete needs can still come first: T3 settles a delegated task and a helper itself the moment each finishes, a parent's follow-up came 10 to 50 s later 15 times on 10 Dec, and any CLI connection in that gap triggers the confirming batch. The task then finds its leases made again from their templates, and a workspace removed (everything pushed) or parked (`docs/workspace.md`).

## The protocol, as built

One JSON object per line each way. The §5.3 sketch plus a request `id`, echoed by the response, so a response is never confused with an interleaved `changed`:

```
→ {"id":1,"method":"initialize","params":{"protocol":"lease-owner/1"}}
← {"id":1,"result":{"protocol":"lease-owner/1","schemes":["t3"]}}
→ {"id":2,"method":"phase","params":{"owners":["t3:thread/9f1c…"],"fresh":true}}
← {"id":2,"result":[{"owner":"t3:thread/9f1c…","phase":"ended","fresh":true,"why":"settled thread \"Findings review\""}]}
→ {"id":3,"method":"ancestors","params":{"owner":"t3:thread/77ab…/agent/a1"}}
← {"id":3,"result":["t3:thread/77ab…","t3:thread/12cd…"]}
← {"method":"changed","params":{"owners":["t3:thread/9f1c…"]}}
← {"id":4,"error":{"message":"…"}}
```

`owner.Answers(batch, result)` turns a `phase` result into `core.Answers`: `active` and `ended` are known, anything else is in `Got` with `Known` false and its `why`, so `lease why` can show it.

`changed`: `lease-t3` watches T3's database folder (kqueue or inotify), rereads the last `phase` request's owners after each write, and names those whose answer moved. Writes during a reread fold into one more. A run starting in a thread that read ended moves it to active, so the hint reaches the daemon before a second ended read could confirm a delete.

## For L8

- Start `lease-t3` with no arguments as a child, stdio piped; it serves until stdin closes. Its stderr is for logs.
- Machine config's path is not in the design; `lease-t3 install --config <path>` takes it. It adds `"t3:thread/$T3CODE_THREAD_ID"` to `[owner] from` (writing `["$LEASE_OWNER", …]` when the key is absent) and `"T3CODE_THREAD_ID"` to `[spawn] drop_env`. It edits through `config.Edit`, lease's one editor of machine config: in place, keeping comments, idempotent, both lines or neither, written atomically (a temp file, fsync, rename) and only when `config.Load` would take the result; it refuses a layout it cannot edit safely (dotted keys, inline tables, a comment inside the array) without touching the file.
- The kill guard calls `lease owns <pid…>` and expects one line per leased pid, `<pid> <lease-id> <owner>` (`wire.Owned`, read with `wire.ParseOwned`), nothing for an unleased pid, exit 0. For a lease owned by `call:<id>`, print the call's own owner. A failure or no `lease` on `PATH` lets the kill through.

## The hooks (enabled at L9)

```json
{"hooks": {"PreToolUse": [{"matcher": "Bash", "hooks": [
  {"type": "command", "command": "lease-t3 hook stamp"},
  {"type": "command", "command": "lease-t3 hook kill-guard"},
  {"type": "command", "command": "lease-t3 hook heavy-guard"}
]}]}}
```

- **Stamper.** A subagent's Bash command (the input has `agent_id`) that mentions `lease` as a word becomes `export LEASE_OWNER='t3:thread/<T3CODE_THREAD_ID>/agent/<agent_id>'; <command>`, through `updatedInput` with no permission decision, so the normal permission flow still runs. The export covers every command of a compound line; an explicit `LEASE_OWNER=` later in the command wins. The thread's own agent is not stamped: machine config names its owner.
- **Kill guard.** Resolves the pids of `kill` (pids, `-<pgid>`, `-1`, `$(…)` and backticks), `pkill` (as `pgrep` with the same matching), `killall` (`pgrep -x`, or a pattern with `-m`/`-r`) and `… | xargs kill`; a signal 0 (`kill -0`, `kill -s 0`, `pkill -0`) sends nothing and passes. It runs a pipeline or substitution ahead of the agent only when every stage is a bare tool on `PATH` that only reads (`lsof`, `pgrep`, `pidof`, `ps`, `grep`, `cut`, `head`, `tail`, `tr`, and `awk` with no program file, `system`, `getline`, pipe or `@` directive), with no assignment prefix, no substitution or backtick, and no redirect to a file. The run is bounded to 2 s and killed as a process group. A heredoc's body is data and is skipped; the commands after it are read. A subshell's parentheses separate commands, and a substitution inside single quotes is text. It denies with `lease: refused: this kill would hit pid <pid> of lease <id>, owned by <owner>; next: lease why <pid>, or leave it to its owner` only when a target belongs to another owner. A thread and its helpers count as one owner. Anything it cannot resolve passes.
- **Heavy guard.** Refuses a command that runs heavy work outside `lease run`, so that every build, suite, render and encode is seen by admission. Which commands are heavy is the user's, never lease's: `heavy.toml` beside the machine config (`~/.lease/heavy.toml`, `$LEASE_ROOT/heavy.toml` for a test install). `commands` lists command lines: the program first, then words that must follow it in order with only flags and their values between them (`pnpm test` matches `pnpm --filter web test`, not `pnpm build test`); each word is a glob matched against the whole word or its base name (`*.test` matches `./dst.test`). A command with any word of `light` (`--help`, `--version`, `--dry-run`) only asks and passes. `docs/heavy.example.toml` is a generic start. The guard reads the line's structure with the kill guard's parser: lists, pipelines, subshells, `{ …; }`, loop bodies, `sh -c`/`bash -lc` scripts and a shell's heredoc or here-string, `eval`, substitutions the shell runs (`$(…)`, backticks, `<(…)`, never inside single quotes), line continuations, leading redirects, wrappers (`env`, `timeout`, `nice`, `nohup`, `time`, `command`, `exec`, `sudo`, `caffeinate`, `stdbuf`, `xargs`), and skips other heredoc bodies, also inside `$(…)`. `lease run … --` covers only the command it wraps and any script that command runs; `lease exec … --` does not, since exec is not admitted; `ssh` and `docker exec` scripts run elsewhere and are not read. It also refuses any line that sets lease's own environment, `LEASE_ROOT`, `LEASE_FAULT_CTL` or `LEASE_UNIT_PREFIX` (`hooks.LeaseEnv`, kept complete by a test), as a prefix, through `env` or with `export`/`declare`; unsetting one passes. The refusal names the fixed line, for `go test ./dst -run TestSeeds | head`:

  ```
  lease: refused: heavy work outside lease run: go test ./dst -run TestSeeds; next: run `lease run -- go test ./dst -run TestSeeds | head`; for a timing run, `lease run --quiet --` instead
  ```

  The fix goes after a command's variable prefix and after `exec`, `command` or `eval` (lease runs a program, not a builtin), before its other wrappers; on a line too long or of several lines, the refusal names the command to put `lease run --` before. **Escape hatch:** a comment `# lease:light <reason>` on the offending command's line lets it through; with no reason it does not. `go run ./scripts/heavycheck` runs the guard over the last week's Claude Code transcripts and prints what it would refuse, by program, so a change to `heavy.toml` is checked against real work first (`-cmd '<line>'` checks one line, `-dump FILE` writes every refusal).
- Each hook prints nothing and exits 0 on any failure of its own, a misconfigured hook name included, since exit 2 would block every Bash call. The heavy guard with `heavy.toml` missing or unreadable lets the call through and prints one line on stderr, `lease-t3: heavy-guard is off, the call goes ahead: <why>`.

## Measured (Mac, 30 Nov 2026)

- The probe (`mcp:launch:6953beff…`, "lease L7 probe thread (throwaway, Mac)"), settled and reopened twice with `t3_thread_organize`, read through `lease-t3 phase`: active, ended, active. Settle writes `settledOverride: "settled"` and `settledAt`; reopen writes `"active"`, clears `settledAt`, sets `unsettledAt`. T3's MCP tools have no delete: T3 issues `thread.delete` only from its UI (and a project delete). Six past deletions show the record: the row stays with `deleted_at` set, since September, and reads ended. The probe's delete leg waits for a delete in T3's UI, then `lease-t3 phase t3:thread/mcp:launch:6953beff4a8fcc49c736bbfcc01f97967146c27971d6d2c69b673c4a7446838e` must print `ended	deleted thread …`.
- A helper of this thread read `running` while it worked and `completed` after.
- `lease-t3` serving the live database sent one `changed` for the settle and one for the reopen, nothing else in 40 s. Following T3's writes for 30 s cost 0.18 s of CPU, 15 MB resident.
- `scripts/t3check`: 200,230 events over 9,925 threads, 20,460 thread snapshots replayed in order. Ended answers for open threads (judged by T3's own `settledAt`, which the classifier does not read, and `deletedAt`): 0. Settle, reopen and delete events whose own snapshot reads otherwise: 0. Runs, turns or messages in a thread while it read ended: 0. Over 6,025 subagent updates, work in a helper's own thread while the helper read ended: 0 (its last assistant message, which lands under a second after its row ends, excepted); one helper resumed after ending. The live projection through the batch path: 9,924 threads, 1,002 active, 8,922 ended, 0 unknown, 0 ended for an open thread. T3 prunes its event log (settles of November have no `thread.settled` event left), so the event types alone cannot be the truth. Breaking the classifier on purpose (reopened reads not active, `running` read ended) fails the check.
- `scripts/t3check` on 5 Dec, Mac: the helper row failed with 6 events, all T3 rewriting a helper's result message `task:<agent>:result` 6 to 19 s after its row ended (4 Dec), with nothing else in the thread after them. The row now also excepts that message's rewrites within a minute; a tool call, a run and any other message after 5 s still count. With the exception it reads 0 and PASSED; reading `running` as ended makes it 47,000 and FAILED.
- `scripts/t3check` on 11 Dec, Mac: the work row failed with 765 events since 9 Dec. 691 were in helpers' own threads (`thread:subagent:…`): T3 settles a helper's thread when the helper completes and leaves it settled when the helper is resumed, but no owner names that thread (0 of 422 owners lease recorded on both machines), and the helper's row reads `running` again 4 ms before its work, which the helper row checks (0). The other 74 were in delegated tasks: each the checkpoint of a run that had already completed and an update leaving it completed, stamped 4 to 49 ms before the settle its completion caused and logged after it. A follow-up still reopens a settled task before its run starts (15 times in the window). The row now skips both; with them skipped it reads 0 and PASSED, and an idle open thread read as ended makes it 27,125 and FAILED.
- Altered schemas on 314 real owners copied with their rows (214 read ended): six alterations, every answer unknown.
- Batch read time on the live 25.3 GB database (WAL 0.1 GB), 300 batches each, at a 1-minute load of 8 on 12 cores (falling from 25):

| owners | p50 | p99 | max |
|---|---|---|---|
| 1 | 0.07 ms | 0.16 ms | 0.47 ms |
| 10 | 0.51 ms | 3.00 ms | 5.12 ms |
| 50 | 2.43 ms | 7.88 ms | 9.78 ms |
| 200 | 8.60 ms | 17.61 ms | 21.48 ms |

About 45 µs per owner; batches never sit on a command's path (§5.3). An earlier run at load 24 to 32 had a p99 of 3.9 ms at 10 owners and 40 ms max at 200: the tail follows the machine's load (inferred).

**2 Dec 2026, runs.** `t3check` on the Mac at 0fac7f2 listed one piece of work in a thread while it read ended: seq 6318452 in `thread:delegated-task:…64e589f8…`, settled at 17:06:20Z. It is a `turn-item.updated` of type `run_interrupt_request` ("Interrupt requested", "Stopped by user") at 17:21:25Z against the thread's only run, which had completed at 17:06:18Z: a stop request recorded against a finished child, with no run, turn or message after it. The replay now counts such stop requests apart (1, no work), judges each event by what `lease-t3` read before it landed, and follows each thread's runs from its `run.created` on; imported history has a lone `running` update per run and no end, so those runs are left out, which only makes the replay stricter. The same run at the head: every bold count 0 (so no `run.created` in a thread that read ended), 0 settles or deletes with a run in flight, 0 active answers for closed threads in the live projection (1,016 active, 9,132 ended, 0 unknown), `run status dropped` 315 of 315 unknown, `PASSED`. Batch times were unchanged within noise: 10 owners 0.51 ms p50, 200 owners 9.50 ms p50. History holds no run that started in a settled thread, so the replay cannot exercise the run rule itself; `TestRunningThreadIsActive` and `TestWatchSendsChanged` do.

## On the OVH box (run by the L4 builder there)

T3 runs there under `/home/edo/.t3`. From a checkout of this repo at the merged head:

1. `go run ./scripts/t3check` (its database defaults to `~/.t3/userdata/statev2.sqlite`; pass `--db` if T3CODE_HOME differs). It must print `PASSED`, and the box's batch times go in its report.
2. The probe: launch one idle throwaway thread on the box (`t3_thread_launch`, no message), then `go run ./cmd/lease-t3 phase t3:thread/<id>` after each of: launch, `t3_thread_organize settle`, `unsettle`, and a delete from T3's UI. It must read active, ended, active, ended. If the box's T3 is at another projection version, every answer reads unknown and the pin needs a bump here first.
3. `go test ./owner/ ./t3/... ./cmd/lease-t3/` on the box.

**Delete leg, Mac (30 Nov 2026):** Edo deleted the probe thread `mcp:launch:6953beff…` in T3's UI; `lease-t3 phase` then printed `ended  deleted thread "lease L7 probe thread (throwaway, Mac)"`. The Mac leg reads active, ended, active, ended.

**OVH leg (30 Nov 2026, run by the L4 builder):** `go run ./scripts/t3check` printed `PASSED` on the box's 1.4 GB database (315 threads, 13,279 events): 0 Ended answers for open threads in the replay and in the live projection, and every altered schema answered unknown for 295 of 295 owners. Batch read times on the live database: 1 owner 0.10 ms p50 / 0.33 ms p99; 10 owners 0.34 / 1.35 ms; 50 owners 1.49 / 2.24 ms; 200 owners 2.80 / 4.91 ms; a first batch of 10 on a fresh reader 2.65 ms (load 1.8 of 24). The probe thread `mcp:launch:7050d5bb…` ("lease L7 probe thread (throwaway, OVH)") read `active` (open), `ended` (settled) after `t3_thread_organize settle`, then `active` after `unsettle`. `go test ./owner/ ./t3/... ./cmd/lease-t3/` passed. T3's tools cannot delete a thread, so the delete leg waits for Edo to delete the probe in T3's UI.
