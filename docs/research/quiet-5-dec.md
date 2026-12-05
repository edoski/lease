# Quiet on the evening of 4 Dec: what the timing runs waited behind

Source: a read-only copy of the Mac's `~/.lease/journal` (every call's records, with `Opened`, `Head` and `Since`) and `~/.lease/daemon.log` (each run's command head and the 90th percentile of its tree's per-second CPU, written at its end), taken on 5 Dec at 01:10. Times are the Mac's (CET). The scripts that read them kept no copy in the repository; each figure below names the record it comes from. An end time read from the journal is the last instant recorded before it, so it can be up to a few minutes early.

Owners: **R** is the speed researcher's delegated task, whose timing runs are the ones that waited. **S** is another delegated task, whose quiet calls' commands the journal does not keep (inferred: the Logbook's sandbox teardowns, which its adapter then wrapped in `--quiet`). **L** is a launch thread that ran two servers as plain runs. **none** is a hook started outside every thread.

## The timeline

| Quiet call | Owner | Opened | At the head | Held | Waited | What it waited behind |
|---|---|---|---|---|---|---|
| 46758 | R | 17:21:40 | 17:21:40 | 18:02:47, drained | 41 min | plain runs; the last to end was a `pnpm gate` at 2.9 cores |
| 73528 | R | 18:47:01 | 18:47:01 | 19:19:46, drained | 33 min | plain runs; the last, a render at 5.4 cores |
| 13122 | R | 19:25:25 | 19:25:25 | 20:01:07, drained | 36 min | plain runs; the last, a render at 1.3 cores |
| 87863 | R | 20:09:49 | 20:09:49 | 20:54:23, drained | 45 min | plain runs; the last, a `node bin/…` that read 0 cores for 1099 s |
| 9038 | R | 20:10:44 | 21:03:39 | 21:03:39 | 53 min | R's own 87863 |
| 86295 | S | 21:13:43 | 21:13:43 | never | 9 min | plain runs, then its CLI left |
| **12563** | R | 21:15:09 | 21:23:10 | never | 48 min | 8 min behind S's 86295, then 40 min at the head behind plain runs, among them L's server 50149 (`sh -c` on a port, 21:05 to 23:05, 0 cores for 7101 s). R's CLI left at 22:03; it would have been refused at 22:23 with 50149 still running |
| 16785 | S | 22:03:39 | 22:03:39 | never | 60 min | refused at its drain's end, 50149 still running; drained the machine 22:33 to 23:03 |
| 5321 | S | 23:03:45 | 23:03:45 | never | 19 min | plain runs, then its CLI left |
| 53072 | S | 23:28:49 | 23:28:49 | never | 60 min | refused at 00:28:49, L's second server 37579 (`sh -c` on a port, 23:05 to 01:05, 0 cores for 7107 s) still running; drained the machine 23:58 to 00:28 |
| 82825 … 93671 (7 calls) | **none** | 00:44 to 01:09 | each at once | never | 15 s to 1.6 min each | each took the head, waited on plain runs and ended at its `--max`; `ls --all` showed each `by :` |
| 8400 | another task | 01:09:46 | 01:10:46 | — | — | 1 min behind ownerless 93671 |

From 22:04 R ran its measurements as plain runs (a 71-minute `chain.sh` from 22:04:55, whose own comment reads "walls noted, not quiet").

## What it shows

1. **Most of the waiting was the drain working as built.** R's five held runs waited 33 to 53 minutes each at the head, the machine drained, and each was held once the plain runs going had ended, all inside #19's bounds.
2. **From 21:05 to 01:05 no quiet call could be held.** L ran two servers in a row as plain `lease run --ports … -- sh -c …` calls, each killed at two hours. I18 holds quiet only when no outside run runs, and a drain stops nothing, so every head in those four hours waited its full 60 minutes and was refused, or its CLI gave up first. Two drains held every new plain run back for 30 minutes for nothing.
3. **From 22:03 on, the queue's head was never a timing run.** It was S's calls (inferred teardowns) or calls with no owner at all. S's calls held the head for 2 h 19 min of the 3 h 7 min from 22:03 to 01:10, and from 00:44 seven calls no agent owned took it in turn, about 8 of the last 26 minutes in all. A waiter saw `by :` and no command, pid or age, so it could not tell a teardown from a timing run, or know that a server would keep the machine from emptying until 23:05.
4. **A timing run waited behind a non-timing quiet call for 8 minutes** (12563 behind 86295). The hours R lost were at the head, behind plain runs (point 1) and the servers (point 2).

## Why the fix is an owner rule and a blocker line, not an idle reading

- **An idle tree lapses, or stops counting as work.** The servers did read idle (0 cores at the 90th percentile over two hours), but so did R's own timing run 46758 (`par-batch.sh`, held 18:02:47 to 18:20:39). Its output shows four 4K renders that used about 5,500 CPU-seconds in that hold, and its tree read **0 cores at the 90th percentile over 1058 s**. The sampler counts only the processes that carry the call's mark, and the renders' work did not. A run held by this rule would have been cut short in the middle of a real timing, and the same rule applied to outside runs would hold quiet beside a render the sampler cannot see. Both break quiet's promise. A run's CPU stays recorded and is not trusted to admit anything. A sampler that misses a run's renders is a platform gap of its own, outside this change.
- **A quiet call whose owner ended is refused or lapses.** No call in the window had an ended owner. S's thread had finished a turn at 14:04, but it stayed open, and `lease ls` shows it as an open thread that was resumed. So the rule would have caught nothing that evening.
- **A quiet call with no owner is refused (I22).** This matches the last stretch exactly: seven ownerless heads in 26 minutes, all from a hook outside every thread. `lease` is for agents only (AGENTS.md), and quiet exists for a timing an agent waits on, so a run no agent owns has none. A run with no owner still runs plain, and inside a running tree it is that tree's work (I15).
- **The waiter sees its blocker.** Point 3 is what kept the waiters blind. A waiting line and `ls --all` now name the head or the hold (owner or "no owner", command, pid, how long), and a head's line names the outside runs it waits on, oldest first, with each one's command and age. R's line at 21:30 would have read `pid 50149 (sh -c), by t3:thread/…, open 25m`: a server, which a timing run cannot wait out.

What this change leaves open: an owned call that asks `--quiet` for non-timing work can still take the head. Only the caller can stop that, and S's adapter now runs its teardowns plain. Long servers run as plain `lease run` calls still keep quiet from being held (point 2). They belong in leases, whose `Ready` state is not outside work. The line now names such a server, so a waiter can see it and act.
