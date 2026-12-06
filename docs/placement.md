# Placement: one `lease run`, on the machine that runs it best

Edo, 6 Dec 2026: "it's stupid that we hardcode to choose one machine or the other. Lease should be designed in such a way that it can automatically redirect the agent on the MacBook or on the OVH box, depending on load and circumstance." On 6 Dec the Mac ran at load 17 to 29 with suites hitting time limits while OVH (24 threads, 31 GiB) sat at load 2.

This note is the design and the record of its prototype (7 Dec). An agent says `lease run -- <heavy cmd>` once. Lease runs it here, or syncs the checkout to the peer, runs it there under the peer's own lease, and streams it back, exit code included. The prototype sits behind `lease run --place`. Without that flag, `run` is unchanged, and nothing is installed for other threads.

Labels as in `design.md`: **measured** was run, **inferred** was reasoned from what was measured.

## Measured (6–7 Dec 2026)

All from the Mac to `amoreg-ovh` on a real amoreg-academy checkout: 1,629 tracked files, a 21 MiB pack and 40,718 objects. The levers are `scripts/place/measure.sh` and `scripts/place/orphans.sh`.

| What | Cost |
|---|---|
| The link | 24 ms RTT, ssh connect 0.40 s, 37 MB/s up and 42 MB/s down (100 MB each way) |
| A. Full `git bundle` of HEAD every run | 1.0 s create and send, 0.9 s to clone there. No warm case |
| B. Kept bare repo on the peer, `git push` | cold 1.3 s, one new commit 0.47 s, checkout 0.41 s, uncommitted diff and untracked files 0.46 s. **Chosen** |
| C. `rsync` of the worktree, git-ignored files left out | cold 1.2 s, unchanged 0.64 s, one file changed 0.64 s |
| The prototype's whole sync (B, warm, one ssh connection) | 0.4 to 0.5 s |
| Dependencies there: `pnpm install --frozen-lockfile --prefer-offline`, OVH's store warm | 1.35 s for a fresh `node_modules` (262 packages, 563 MB), 0.35 s when unchanged |
| Inputs outside git: academy's `content/` (734 MB, 313 files) | rsync cold 14 s, unchanged 0.6 s |
| The rest of academy's git-ignored inputs | `build/` 6.5 GB (10,136 files), `cache/` 3.8 GB, `out/` 468 MB: about 2 min cold for `build/` at the link's rate (inferred), seconds once warm |
| Deciding: `lease ls --all` on each machine | 3.4 s on the Mac, 6 to 17 s on OVH under load, because it sizes every lease folder. The build needs a structured state op (below) |
| The studio suite (`pnpm -C studio test`, 1,326 tests) | Mac at load 4.5: 86 s, and the suite itself took the Mac to load 22.6. Mac at load 14.6: 133 s. OVH at load 2.4 and 10.6: 135 s and 142 s |
| The Mac's last 34 h of `lease run` (history.jsonl) | 3,180 runs, 38.4 h of running and 12.0 h of waiting. `node --test`, `pnpm gate`, `pnpm -C`, Daedalus and e2e runs are 13 of those 38 h |

What the numbers say:

- **Moving the checkout costs about a second.** The cost of a move is the decision (until the state op exists), the dependencies (a second once the peer's store is warm) and the inputs outside git, which are 0.6 s for warm `content/` and minutes for a cold 6.5 GB `build/`.
- **A move frees the Mac. It does not make a calm Mac's suite faster.** On a calm Mac the suite runs in 86 s against OVH's 135 s. Its wall time comes from a few long encode tests (24 to 29 s each, the same on both machines) and from per-core speed, where an M2 Max core beats a 5900X thread on this suite (measured, by wall time). The suite gains from moving once the Mac is loaded: it took 133 s at load 14.6, and at load 17 to 29 it slows further (inferred). It also adds about 18 to the Mac's load, which hurts every timing run on the Mac.
- **A move can change results.** On OVH two audio tests fail that pass on the Mac (`studio/test/balance.test.mjs`). They measure loudness with ffmpeg, and OVH has ffmpeg 8.0.1 against the Mac's 9.0.2 (inferred cause). One lease-timing test failed once on OVH under load 10 to 17 and passed on the next run (flaky, inferred). Three tests fail on both machines at that commit: two need the git-ignored film stores and one is the base's own failure.
- **History matters.** One test reads a commit from another branch (`089ff9a6`). With only HEAD pushed it fails there, so the sync pushes the remote-tracking refs too, and costs nothing extra once warm.

## The placement rule

The decision belongs to the CLI on the agent's machine. It is a client of both daemons. Each daemon stays a single-machine reducer: the core, the journal and admission do not change, and no state crosses machines. Code: `place/place.go` (pure, tested), `cmd/lease/place.go`.

**Inputs.** For each machine: cores, the 1-minute load, the sampler's busy cores, available memory against the floor and whether the floor holds, the quiet queue (held, draining, or only waiting), and, for each tool the job names, its version there. For the job: whether it may move, the tool versions it needs, and its expected busy cores, which is work.json's p90 for its work key (9.2 cores for `pnpm -C` after the first run).

**Order.** The first rule that applies decides:

1. **Must stay**, with the reason printed. The job is declared to stay. It is a timing run (`--quiet`), since a timing is compared on its own machine. It uses leases or ports on this machine (`lease run <lease> --`, `--ports`). It is not in a git checkout.
2. **Peers that cannot take it** are named and dropped: unreachable, or its lease does not answer; its memory is below the floor; a quiet run holds it or it drains for one, so a plain run would wait there; a tool is missing or at another version (`ffmpeg 8.0.1, not 9 (here 9.0.2)`).
3. **Here would wait** (the floor holds, or a quiet run holds or drains this machine): the job goes to the fit peer with the most free cores.
4. **Here has enough**: free cores (cores less the larger of load and busy) at least the job's expected cores. It stays. Here is preferred, because a move costs a sync and a calm Mac runs this suite faster.
5. **A peer is clearly freer**: a fit peer with at least `Margin` (2) more free cores than here takes it. Otherwise it stays. The margin keeps two near-equal machines from trading jobs on noise.

`--place <peer>` asks for a peer by name. It goes there if that peer fits, and never otherwise.

**In the build:** step 4 compares predicted finish times instead of free cores, once history.jsonl has a few runs of the work key on each machine. Wall time against load per machine is what the suite showed (86 s calm Mac, 133 s at load 14.6, 135 s on OVH). Until then the free-core rule stands.

## What may move and what stays

**May move**, once declared: test suites, makes, renders that need no local hardware, gates and benches that are not compared with a run on this machine.

**Stays**, always: `--quiet` runs; same-machine A/Bs; the Mac-path renderer check and anything on Apple hardware (the VideoToolbox encoder, Apple `container`); anything that uses a leased port, a local dev server or a lease on this machine; anything not in a git checkout.

**How it is declared.** In the build, a repo declares its movable commands in `lease.toml`, so the agent's command needs no flag:

```toml
[place.studio-test]
match = "pnpm -C studio test"            # the heavy guard's word matching (lease-t3 hook heavy-guard)
tools = { node = "24.", ffmpeg = "9" }   # version prefixes the peer must have
prepare = "pnpm install --frozen-lockfile --prefer-offline"
with = []                                # inputs outside git, synced by rsync, e.g. "content"
fetch = []                               # artefacts brought back, e.g. "studio/test-results"
```

A command that matches no entry stays. The prototype takes the same fields as flags: `--place auto|here|<peer>`, `--tool k=v`, `--prepare`, `--with`, `--fetch`.

## Getting the work there

Per repository the peer keeps a bare repo, and per checkout one work folder: `~/.cache/lease/place/<repo>/repo.git` and `w-<checkout>`, keyed by the origin machine and path. Keeping the folder keeps `node_modules` warm. Each run then:

1. **Pushes** HEAD and the remote-tracking refs into the bare repo (`refs/place/<checkout>/…`), over the same ssh connection. Only missing objects travel.
2. **Checks out** that commit in the work folder and cleans it like CI: `git clean -ffdx`, keeping `node_modules` and the declared inputs.
3. **Applies** the uncommitted state as one tar on stdin: `git diff HEAD --binary` and the untracked files git does not ignore.
4. **Syncs** the declared inputs outside git with `rsync -a --delete`.
5. **Runs** `prepare && <cmd>` there as `lease run --placed`, under the peer's lease, with stdout and stderr streamed separately and the exit code passed through.
6. **Fetches** the declared artefacts with rsync, after a failed run too.

Why B over A and C. A full bundle never gets warm. rsync is as fast for the tracked tree but carries no history, and history is an input (the `089ff9a6` test). Its `--delete` with ignore filters also has to be kept in step with git's own rules.

**Inputs outside git** move only when declared, and only what is declared. Academy's film stores are 11 GB. A job that needs them either declares the paths it reads and pays the cold copy once, or stays (`stay = "reads the film stores"`). Production content is never pulled from production. It comes from the Mac's checkout as the job sees it.

**Work folders** are removed when their origin checkout is gone. The placing CLI lists them at each placement and removes the ones whose path no longer exists here. The prototype does not do this yet.

## Failure and safety

The peer end is a normal `lease run` call on the peer. It has the same identity rules, mark, OOM score, journal and cleanup as a local run. Its CLI is the call (I12). It runs as `edo` over Edo's existing ssh key. OVH gets no new key, token or user. The environment does not travel. Only the owner is passed, as `LEASE_OWNER`. In the build a recipe names any further variables it needs.

**The heartbeat.** The placing CLI writes a byte to the peer end's stdin every 5 s. The peer end gives its command `/dev/null` for stdin and watches the heartbeat. If the heartbeat ends, or stays silent for 20 s, the peer end sends HUP to the command's group, then TERM after 5 s, then exits after another 5 s, and its daemon stops whatever is left. ssh runs with `ServerAliveInterval=5` and `ServerAliveCountMax=3`.

| Failure (measured, a placed `sleep`) | The command on OVH |
|---|---|
| The Mac's CLI `SIGKILL`ed | gone in 1 s (the heartbeat pipe closes) |
| The Mac's ssh `SIGKILL`ed | gone in 0 s |
| Ctrl-C (`SIGINT`) on the Mac's CLI | gone in 0 s, exit 129 |
| The link frozen (the ssh master `SIGSTOP`ped: no heartbeat, no keepalive) | gone in 21 s ("no heartbeat for 20s") |
| The OVH end's CLI `SIGKILL`ed | gone in 0 s (the daemon's I12). The Mac prints `lost amoreg-ovh (ssh exit 255)` and exits 255 |

No processes were left on either machine after these runs (`pgrep` on both).

**The owner across machines.** OVH's `lease-t3` answers `unknown` for a Mac thread, because the thread is missing from its T3 database, and unknown keeps. For a run that does not matter, because the call lives with its CLI. A `lease get` inside a placed run would make a lease that OVH never deletes. In the build, a lease got inside a placed call is the call's and is deleted when the call ends. The prototype does not cover this case. The studio suite gets no lease.

**Admission on the peer.** A placed run is plain work there. It obeys the peer's floor, quiet holds and drains like any plain run. Step 2 avoids a peer where it would wait.

## Visibility

- Every placed run prints the decision first, `lease: place: <machine>: <why> (decided in …)`. A move then prints its sync, `lease: place: synced <checkout> to <peer>:~/<folder> in 0.4s`, the peer's own `lease: exit=… load=…/24` line, and last `lease: place: ran on <peer> exit=<n> total=… (decide+sync …, run …, fetch …)`.
- `lease ls --all --peers` (prototype) prints this machine's state, then each peer's. In the build, `lease ls --all` shows both by default. A placed call is listed on its origin machine as `placed: <peer> …` and on the peer with its owner. Each side's history.jsonl records its half.
- The decision needs a fast state read. `ls --all` sizes lease folders and took up to 17 s. The build adds a wire op that returns the machine readings, the quiet queue and the floor as JSON from the daemon's memory, as `lease state` does for leases in 5 ms.

## The prototype's runs (7 Dec 2026, academy at e30c58f5)

| Run | Decision line | Result |
|---|---|---|
| Mac calm, OVH busy | `edos-macbook: here has 7.5 free cores for its 6.7 (load 4.5/12)` | ran on the Mac: 86 s, 1,326 tests, the 3 failures the base has |
| Mac at load 18, OVH at 6 | `amoreg-ovh: here has -6.1 free cores for its 9.2 (load 18.1/12); amoreg-ovh has 18.0 (load 6.0/24)` | ran on OVH and streamed back: 149 s in all (8.1 s deciding and syncing, 141 s running), exit 1. The base's 3 failures plus the 2 ffmpeg audio tests |
| ffmpeg declared | `edos-macbook: stays: no peer fits; not amoreg-ovh: ffmpeg 8.0.1, not 9 (here 9.0.2)` | stays |
| `--quiet` | `edos-macbook: stays: a timing run (--quiet) is measured on its own machine` | stays |

To run it: build `./cmd/lease` for the Mac and for linux/amd64, copy the Linux build to the peer's `~/.cache/lease/place/bin/lease`, then from a checkout:

```
LEASE_PLACE_PEERS=amoreg-ovh LEASE_PLACE_LEASE=.cache/lease/place/bin/lease \
  <build>/lease run --place auto --tool node=24. \
  --prepare 'pnpm install --frozen-lockfile --prefer-offline --reporter=silent' -- pnpm -C studio test
```

**Left for the build:** the state op; the `[place]` declarations in `lease.toml`, read from the checkout the way recipes are; a placed call recorded on the origin machine; call-scoped leases inside a placed call; pruning work folders; `[place] peers` in the machine config in place of the environment variable; and predicted finish times in step 4.

## Open choices

1. **What moves without a flag.** Default: only commands a repo declares in `lease.toml` `[place.*]`. The alternative is every heavy-guard command, which would move tests that read local state without saying so.
2. **ffmpeg on OVH.** The studio suite needs ffmpeg 9 to give the Mac's results. Default: install ffmpeg 9 on OVH, then declare `ffmpeg = "9"`. Until then the suite declares it and stays.
3. **Direction.** Default: the Mac places onto OVH only. Placing from OVH onto the Mac needs an ssh key on OVH that the Mac accepts, which is a new secret.
4. **Leases inside a placed run.** Default: owned by the call and deleted when it ends. The alternative is to keep them for the Mac thread, which needs OVH to ask the Mac's T3.
5. **The rule's step 4.** Default: free cores now, and predicted finish times once each work key has history on both machines.
6. **The film stores.** Default: a job declares the paths it reads and pays the cold copy once. The alternative is OVH keeping its own copy from the Academy's publishing.
