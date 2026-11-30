# `lease` design experiments (30 Nov 2026)

Goal: settle, by measurement, the forks the arena could not settle by argument, for the ideal `lease`: a machine-level, project-agnostic tool through which agents request, use and release reserved computation on Edo's Mac and his Linux OVH box.

Context: `../arena/judge.md` (the forks table) and `../arena/candidate-2/design.md` (the base). Each experiment states its hypothesis, the predicted result for each option, and the threshold that decides between them. Report raw numbers and the exact commands, labelled measured. Follow the benchmark discipline in `~/.claude/skills/benchmark-checklist/SKILL.md`: record the machine's load (`uptime`, and on the Mac `memory_pressure`) with every sample, and repeat until the spread is clear.

## Fences (all experiments)

- Never touch Edo's running resources:
  - eve instance 0;
  - the Academy review stack, its heal job and the practice host on ports 13773, 5733, 5735, 5790 and 5791;
  - the logbook daemon;
  - Colima's `default` profile;
  - anything you didn't start.
  Kill only by the pid you recorded, never by name or pattern.
- Every state folder lives under one root per experiment, `~/.lx/<exp>/`, which keeps socket paths short. Delete it at the end. VMs use their own profile named `lease-exp-*`, deleted with its disk (`limactl delete -f` or `colima delete --data -f`). Containers are removed with `-v`.
- If the Mac's 1-minute load is above 24 (on 12 cores) or `memory_pressure` shows less than 20% free, wait, and say so. Never run two eve sandboxes at once when free memory is under 8 GB.
- No remote hosts. Linux runs in a local VM.
- Before your final report, list everything you created and confirm each item is gone.

## Mac experiments (E1, E3, E4-mac, E5, E6-mac): need an eve checkout with dependencies installed

**E1. The process mark on macOS.**
- Bring up, each under its own lease-like root `~/.lx/e1/<id>/` with `XDG_STATE_HOME` and `TMPDIR` inside it and `LEASE_MARK=<id>.1` in the environment:
  - (a) an eve sandbox (`pnpm -s sandbox up --pg --api` in `apps/server`);
  - (b) a practice host (`pnpm -s sandbox practice up` with the smallest settings eve allows);
  - (c) one Playwright Chromium launched from a Node script;
  - (d) a plain `pg_ctl` Postgres.
- Read every process's initial environment (`ps -E -ww -o pid,ppid,pgid,command` as the same user, or a small C or Go helper that uses `KERN_PROCARGS2`) and its pgid and session.
- For each candidate mark, count the processes it catches out of all the lease's real descendants, plus false matches among everything else on the machine:
  - (1) `LEASE_MARK` exact;
  - (2) `TMPDIR` prefix only;
  - (3) any env var with the lease-dir prefix;
  - (4) process group or session.
- Also run a separate "agent command" with its own `TMPDIR` that is NOT under the lease, and confirm that no mark catches it.
- Hypothesis: (1) misses eve's services (eve's `PARENT_KEYS` allowlist drops unknown env), (2) catches them, and (4) misses Chrome.

**E3. Port stability across stop and resume.**
- Two to three eve sandboxes, each with its own state home under `~/.lx/e3/`, cycled through eve's own `stop` and resume (`up`) 10 times each, interleaved.
- Count three things:
  - ports that change between cycles;
  - bind errors;
  - URLs printed by `up` that point at a port the sandbox does not own.
- Decides whether eve needs `LEASE_PORT_*` grants. They are needed if ports move or clash in more than 0 of the cycles that an agent's URLs depend on.

**E4. fsync cost.**
- Run Go's `os.File.Sync`, which issues `F_FULLFSYNC` on darwin, on small files (about 1 KB, replaced atomically with a rename), 1000 times on the Mac's disk under `~/.lx/e4`.
- Report p50, p99 and the maximum. Decides whether a journal or one atomic file per lease is affordable within a 20 ms budget for `get`.

**E5. Does a courtesy stop matter?**
- Time eve's resume in three cases, 3 runs each:
  - (a) after its own `stop`;
  - (b) after a hard kill of the sandbox's whole process set, done only by recorded pids, with its state folder kept;
  - (c) a fresh `up` after `down`.
- The claim to test is 43 s for a resume after a stop against 97 s after a delete.
- Decides whether `lease` must run the repo's own stop when it sheds a lease, or whether a kill plus keeping the folder is as fast.

**E6-mac. A database clone against a fresh build.**
- Time two ways to get eve's migrated test database:
  - (a) built fresh: a new database with every migration applied, the way eve's DB tests and CI do it;
  - (b) a clone from a template database, using `CREATE DATABASE … TEMPLATE`, and also a cloned data folder (`cp -c` of the cluster on APFS) where that works.
- 5 runs each, on Postgres 16 with pgvector if available (as CI uses), otherwise say which version.

## Linux experiments (E2, E4-linux, E6-linux): local Lima VM `lease-exp-linux` (Ubuntu, as close to 26.04 and systemd 259 as available; say which)

Set up linger and a user systemd manager in the VM.

**E2. The containment unit for a launcher.**
- The script `launcher.sh` starts two background daemons (`sleep infinity`, or a small HTTP server) with `setsid` and `nohup`, then exits 0. That is eve's `up` pattern.
- Compare three units:
  - (a) `systemd-run --user --scope --slice=lease-x.slice` running it from an outer process;
  - (b) `systemd-run --user --unit … -p Type=oneshot -p RemainAfterExit=yes`;
  - (c) the same as (b) without `RemainAfterExit`.
- For each one, check: do the daemons survive the launcher's exit? Does stopping the unit kill them? Does `cgroup.kill` on the slice kill all of them? And does stopping a *different* simulated "agent" scope (start one with `systemd-run --user --scope --slice=app-t3code-agents.slice`, start the launcher from inside it in variant (a2), then stop it) take the daemons down?
- Also time `StartTransientUnit` with `systemd-run` over 100 starts.

**E4-linux.** E4 on ext4 inside the VM, labelled clearly as a VM disk.

**E6-linux.** E6 with Postgres 17 and pgvector from apt (as on OVH), on ext4, where there is no reflink: `CREATE DATABASE … TEMPLATE` against a fresh build with migrations. Use eve's migrations from a checkout read through the VM's host mount, or a representative schema of the same size if that is impractical, and say which.

## Output

Write `E<n>.md` per experiment next to this file, plus a `RESULTS.md` with one row per experiment: hypothesis, numbers, verdict (VERIFIED, NOT VERIFIED or INCONCLUSIVE), and which design option it selects.
