# Placement: one `lease run`, on the machine that runs it best

Edo, 6 Dec 2026: "it's stupid that we hardcode to choose one machine or the other. Lease should be designed in such a way that it can automatically redirect the agent on the MacBook or on the OVH box, depending on load and circumstance." On 6 Dec the Mac ran at load 17 to 29 with suites hitting time limits while OVH (24 threads, 31 GiB) sat at load 2.

An agent says `lease run -- <cmd>` once. When the checkout's `lease.toml` declares that command in `[place]`, lease runs it here or on a peer, whichever runs it best now. A move pushes the checkout to the peer, runs the command there under the peer's own lease, and streams it back with its exit code, and the declared artefacts come back. Everything else runs as before. Edo chose each default below on 7 Dec ("go with defaults").

Labels as in `design.md`: **measured** was run, **inferred** was reasoned from what was measured.

## Measured (6–7 Dec 2026)

All from the Mac to OVH (ssh alias `ovh` below) on a real academy checkout: 1,629 tracked files, a 21 MiB pack and 40,718 objects. The levers are `scripts/place/measure.sh` (moving a checkout three ways) and `scripts/place/placecheck.sh` (the whole path and its failures).

| What | Cost |
|---|---|
| The link | 24 ms RTT, ssh connect 0.40 s, 37 MB/s up and 42 MB/s down (100 MB each way) |
| A. Full `git bundle` of HEAD every run | 1.0 s create and send, 0.9 s to clone there. No warm case |
| B. Kept bare repo on the peer, `git push` | cold 1.3 s, one new commit 0.47 s, checkout 0.41 s, uncommitted diff and untracked files 0.46 s. **Chosen** |
| C. `rsync` of the worktree, git-ignored files left out | cold 1.2 s, unchanged 0.64 s, one file changed 0.64 s |
| Dependencies there: `pnpm install --frozen-lockfile --prefer-offline`, OVH's store warm | 1.35 s for a fresh `node_modules` (262 packages, 563 MB), 0.35 s unchanged |
| Inputs outside git: academy's `content/` (734 MB, 313 files) | rsync cold 14 s, unchanged 0.6 s |
| The rest of academy's git-ignored inputs | `build/` 6.5 GB (10,136 files), `cache/` 3.8 GB, `out/` 468 MB: about 2 min cold for `build/` at the link's rate (inferred), seconds once warm |
| Deciding | 0.1 to 0.5 s with the machine op. The prototype read `lease ls --all`, which sizes every lease folder: 3.4 s on the Mac, 6 to 17 s on OVH |
| From the decision to the command starting on OVH, the academy checkout | 1.7 s (push 1.5 s) |
| The studio suite (`pnpm -C studio test`, 1,326 tests) | Mac at load 4.5: 86 s, and the suite alone took the Mac to load 22.6. Mac at load 14.6: 133 s. OVH at load 2.4 and 10.6: 135 s and 142 s |
| The Mac's last 34 h of `lease run` (history.jsonl) | 3,180 runs, 38.4 h of running and 12.0 h of waiting. `node --test`, `pnpm gate`, `pnpm -C`, Daedalus and e2e runs are 13 of those 38 h |

What the numbers say:

- **Moving a checkout costs about a second.** A move's real costs are the dependencies (a second once the peer's store is warm) and the inputs outside git (0.6 s for warm `content/`, minutes for a cold 6.5 GB `build/`).
- **A move frees the Mac. It does not make a calm Mac's suite faster.** The suite runs in 86 s on a calm Mac against 135 s on OVH. Its wall time comes from a few long encode tests (24 to 29 s each) and from per-core speed, where an M2 Max core beats a 5900X thread (measured, by wall time). A loaded Mac loses that lead: 133 s at load 14.6. The suite also adds about 18 to the Mac's load, which hurts every timing run there.
- **A tool's version changes results.** OVH's packaged ffmpeg 8.0.1 fails two loudness tests that pass with the Mac's 9.0.2 (`studio/test/balance.test.mjs`). With a 9.0 build on OVH's PATH all five tests pass (measured). So an entry names its tools, and the rule refuses a peer with another version.
- **History is an input.** One test reads a commit from another branch (`089ff9a6`), and eve's gate diffs against `origin/HEAD`'s branch (`git merge-base origin/main HEAD`), so a placed run sees the checkout's git state as a run here does: its branch, upstream, local branches, tags and remote-tracking refs. Once warm, that costs nothing extra in the push and about 0.08 s at the peer for eve's 1,650 refs (measured 11 Dec).

## The placement rule

The CLI on the agent's machine decides. It is a client of both daemons: this machine's through the machine op (`wire.OpMachine`, answered from the daemon's own readings, with no folder walks), and each peer's through one ssh call to `lease place-probe`. Each daemon stays a single-machine reducer. The core does not change and no state crosses machines. Code: `place/place.go` (pure, tested) and `cmd/lease/place.go`.

**Inputs.** For each machine: cores, the 1-minute load, the sampler's busy cores, available memory against the floor and whether the floor holds, the quiet queue (held, draining or only waiting), each named tool's version, and the entry's past runs there. Only runs that exited 0 and started within 10 s count, since their load at open is the load they ran at. Each run is keyed by its repository and entry. For the job: its entry, and its expected busy cores, which is work.json's p90 for its work key.

**Order.** The first rule that applies decides:

1. **Runs here without deciding:** the command matches no `[place]` entry of its checkout's `lease.toml`, nor one of this machine's `[place.run]` entries that work.json records using 2 cores or more (`place.Heavy`), or the run is inside a running call's tree, since its call already decided. When two entries match, the one with the most words in `match` wins; the checkout's entry wins over this machine's.
2. **Stays, with the reason printed:** it is a timing run (`--quiet`), which is measured on its own machine; it uses leases or ports here (`lease run <lease> --`, `--ports`); `--place here`; or this machine names no peers.
3. **Peers that cannot take it** are named and dropped: unreachable or no lease answers (a peer that did not answer is not asked again for a minute, so a down peer slows no run); memory below the floor; a quiet run holds it or it drains for one, so a plain run would wait; a tool missing or at another version (`ffmpeg 8.0.1, not 9.0 (here 9.0.2)`). `--place <peer>` takes that peer if it fits, and never otherwise.
4. **Here would wait** (the floor holds, or a quiet run holds or drains this machine): the fit peer with the most free cores takes it.
5. **History decides once there is enough.** If at least 3 of the entry's past runs on this machine and on a fit peer opened within 0.25 load per core of each machine's load now, their medians predict both run times. The job moves only when the peer's prediction plus 5 s (a move's own cost) is 10% under here's. For example, 86 s on a calm Mac beats OVH's 135 s, while a Mac where the suite took 200 s loses to it.
6. **Without that history, heavy work goes to a peer with room** (Edo, 11 Dec): a job work.json records using 2 cores or more moves to the fit peer with the most free cores when that peer has its cores free, whatever here's load. On 5 to 11 Dec `node --test` (8.7 cores) and `pnpm gate` (4.4) ran 19 hours on the Mac, at load 6 to 21 of 12, declared nowhere, while OVH sat at load 3 of 24. Measured history, once there is enough, still decides first: a calm Mac that runs a suite faster keeps it.
7. **Otherwise free cores decide.** Free cores are cores less the larger of load and busy. The job stays if here has its expected cores free. It moves if a fit peer has at least 2 more free cores than here. Otherwise it stays. Here is preferred because a move costs a sync and a calm Mac runs this suite faster.

**Direction.** The Mac places onto OVH only (only its config names a peer). Placing from OVH onto the Mac would need an ssh key on OVH that the Mac accepts, which is a new secret. OVH's `lease ls --all` still lists the runs placed on it.

## Declaring what may move

A repository declares its movable commands in its `lease.toml`, and a machine its own for every checkout in its config's `[place.run.<name>]`, with the same keys; a machine's entry places a command only once work.json records it heavy, and a checkout's entry for the same command wins. A command that matches no entry stays:

```toml
[place.studio-test]
match = "pnpm -C studio test"                   # the command's words, matched as the heavy guard matches (cmdmatch)
tools = { node = "24.", ffmpeg = "9.0" }        # version prefixes the peer must have
prepare = "pnpm install --frozen-lockfile --prefer-offline --reporter=silent"   # run there first, in the checkout
with = []                                       # inputs outside git it reads, e.g. "content"
fetch = []                                      # artefacts brought back, e.g. "studio/test-results"
```

`with` and `fetch` must be clean paths inside the checkout. The command runs in the same folder of the checkout as the caller, with its arguments and its `--max`. It runs with the peer's environment: nothing of the agent's environment travels, so no secret reaches the peer, and a run that needs a variable the agent set stays here with `--place here`.

**May move,** once declared: test suites, makes, renders that need no local hardware, gates and benches that are not compared with a run on this machine. **Stays:** timing runs; same-machine A/Bs (`--place here`); the Mac-path renderer check and anything on Apple hardware (VideoToolbox, Apple `container`); anything using a leased port, a local dev server or a lease here; anything not in a git checkout or not declared.

**The machine config** (`~/.lease/config.toml`):

```toml
[place]
peers = ["ovh"]        # ssh hosts a declared run may move to (the Mac's)
lease = ".local/bin/lease"    # the lease CLI on the peers, relative to their home (the default)
path = ["/home/edo/.local/lib/ffmpeg-9.0/bin"]   # OVH's: folders before PATH for runs placed here, and for the tool versions it reports
```

The Mac's own entries, for the heavy commands of its history (`node --test`, and `pnpm gate`, which also matches `pnpm -s gate`), in any checkout whose `lease.toml` does not declare them. A placed run has the peer's environment and none of this machine's leases, so a machine entry names only commands that need neither; a repository's test suite that reads a local lease stays undeclared here, or declares itself with what it needs (`with`):

```toml
[place.run.node-test]
match = "node --test"
tools = { node = "24." }
prepare = "[ -z \"$(git ls-files ':/pnpm-lock.yaml')\" ] || pnpm install --frozen-lockfile --prefer-offline --reporter=silent"

[place.run.pnpm-gate]
match = "pnpm gate"
tools = { node = "24.", pnpm = "11." }
prepare = "pnpm install --frozen-lockfile --prefer-offline --reporter=silent"
```

`path` gives runs placed on OVH the tool versions the Mac has, without changing what OVH's own agents run. OVH's ffmpeg 9.0 is BtbN's 9.0-branch build (`n9.0.2-982`), checksum-checked, in `~/.local/lib/ffmpeg-9.0`.

## Getting the work there

On the peer, under its lease root, each repository gets a bare repo (`~/.lease/placement/<repo>/repo.git`; `placement` because five-letter names are lease keys). Each checkout gets a work folder per run that runs at once (`w-<checkout>.<n>`, never refused by a count) and one inputs folder (`in-<checkout>`). Folders are keyed by the placing machine's id (`~/.lease/machine-id`, made once, since a Mac's host name changes with its network) and the paths. Keeping them keeps `node_modules` warm. A run:

1. **Pushes** HEAD, the local branches, the tags and the remote-tracking refs into the bare repo (`refs/place/<checkout>/…`, with `--prune`, so a branch deleted here goes there), and rsyncs the declared inputs into the inputs folder, in parallel over one shared ssh connection. Only missing objects and changed files travel.
2. **Opens one ssh session** to `lease run --placed <spec> -- <cmd>` on the peer. Its stdin carries the uncommitted state (`git diff HEAD --binary` and the untracked files git does not ignore, as one tar with its length first), then the heartbeat.
3. **The peer end** takes the first free work folder under a lock it holds for the run's life, so two runs of one checkout never clean each other's folder, and holds its repository's folder against removal. Each work folder is a repository of its own whose objects are the bare repo's (`objects/info/alternates`), so two checkouts of one repository never see each other's refs; a ref per work folder in the bare repo (`refs/place/<checkout>/work/…`) keeps the commit it uses from the bare repo's gc, as a worktree's HEAD did. It checks out the commit, makes its refs the checkout's (branches, tags, remote-tracking refs, writing only those that changed), remakes the symbolic refs a push carries as plain ones (`origin/HEAD`), puts HEAD on the checkout's branch when that branch is at the commit (else it says so and stays detached), writes the remotes' url (without a password or an http token) and fetch and the branch's upstream into `.git/place.config`, and cleans the folder like CI (`git clean -ffdx`, keeping `node_modules`). On 11 Dec 2026 eve's gate, placed on OVH, died on `git merge-base origin/main HEAD`: the work folders were worktrees of the bare repo, where the pushed refs sat only under `refs/place/`. It applies the uncommitted state, links the inputs, and runs `prepare && <cmd>` as an ordinary call of its own lease, from the caller's folder in the checkout, with `[place] path` before PATH for the command's own program too. stdout and stderr stream back separately. The exit code is the command's.
4. **Artefacts** are copied out of the work folder before its lock is released, and fetched with rsync, after a failed run too. A copy a placing CLI never fetched goes after an hour.

If any step before the command starts fails (the push, an input's rsync, an uncommitted state over 1 GiB, a peer with no answer), the command runs here and says why: `lease: place: sync to ovh: …; running it here`.

Why a kept bare repo, over a bundle or rsync. A full bundle never gets warm. rsync is as fast for the tracked tree but carries no history, and history is an input (the `089ff9a6` test).

**Inputs outside git** move only when declared, and only what is declared. Academy's film stores are 11 GB. A job that reads them declares the paths and pays the cold copy once. Content is never pulled from production. It comes from the checkout as the job sees it.

**Clean-up.** Each placement sends the peer the keys of this machine's checkouts whose paths no longer exist. The peer removes their work folders, each only if no run holds its lock, and their inputs and pushed refs once no folder of theirs is left. A repository's folder goes once it has no checkout left, nothing has probed it for an hour, and no run holds it.

## Failure and safety

The peer end is a normal `lease run` call on the peer. It has the same identity rules, mark, OOM score, journal and cleanup as a local run, and its CLI is the call (I12). It runs as `edo` over Edo's existing ssh key, so OVH gets no new key, token or user. Its owner is the placing thread's (`LEASE_OWNER`). The command's own leases are owned by its call (`call:<id>`) and are deleted when it ends, because OVH cannot ask the Mac's T3 about a Mac thread.

**The heartbeat.** The placing CLI writes a byte every 5 s. The peer end gives its command no stdin and watches the heartbeat. If the heartbeat ends, or stays silent for 20 s, the peer end sends HUP to the command's group, then TERM after 5 s, then exits after another 5 s, and its daemon stops whatever is left. ssh runs with `ServerAliveInterval=5` and `ServerAliveCountMax=3`.

`scripts/place/placecheck.sh` runs on test installs of this checkout's lease on the Mac and on OVH, each with its own root, activation and config. It touches neither machine's own lease. Like `measure.sh`, it takes the peer as its argument, or else the first of the Mac's `[place] peers`, so no host name lives in the repo. Its last run, on 7 Dec at this branch's head, passed 26 of 26 legs:

| Leg | Result |
|---|---|
| A placed run end to end: commit, uncommitted diff, untracked file, input outside git, `prepare`, stderr, exit code 7, a fetched artefact, the decision and end lines | all on OVH, as declared |
| A run from a subfolder; a command found only on the peer's `[place] path`; a declared input that is missing | runs in the same folder there; runs; runs here, saying why |
| An undeclared command; `--quiet`; `--place here` | runs here silently; stays; stays |
| Two runs of one checkout at once | two work folders (`.0`, `.1`), both pass |
| `lease ls --all` while one runs | here: `placed: pid … on ovh` and `peer ovh: load …`; on OVH: `placed here: pid … from edos-macbook` |
| A lease got inside a placed run | deleted when the run ends |
| The Mac's CLI `SIGKILL`ed | gone from OVH in 0 s |
| The Mac's ssh `SIGKILL`ed | gone in 1 s |
| Ctrl-C on the Mac's CLI | gone in 0 s |
| The link frozen (the ssh master `SIGSTOP`ped: no heartbeat, no keepalive) | gone in 20 s |
| The OVH end's CLI `SIGKILL`ed | gone in 0 s (the daemon's I12) |
| Afterwards | no process of the runs on either machine |
| A gone checkout | its work folders pruned at the next placement |

## Visibility

- A placed run prints the decision first, `lease: place: <machine>: <why> (decided in …)`. A move then prints its push, the peer's own `lease: exit=… load=…/24` line, and last `lease: place: ran on <peer> exit=<n> <total> (to start …, run …, fetch …)`.
- `lease ls --all` lists `placed: pid <n> (<cmd>) on <peer>, by <owner>, open <dur>; <why>` for runs placed from here, `placed here: pid <n> (<cmd>) from <machine>, …` for runs placed here, and one `peer <name>: load …, cpu …, memory …` line per peer.
- Each machine's history.jsonl records its half. A run of an entry carries `place` (`<repo>/<entry>`), the load per core it opened at and its `exit`, and a run placed there also carries `from`. That is what step 5 predicts from.

## The academy studio suite through the build (7 Dec 2026)

Test installs on both machines; the academy scratch clone at e30c58f5 with `[place.studio-test]` above added to its `lease.toml`.

| Run | Decision line | Result |
|---|---|---|
| The rule's own choice, Mac at load 4.2 | `edos-macbook: here has 7.8 free cores for its 1.0 (load 4.2/12)` | on the Mac: 96 s, 1,326 tests, the 3 failures the base has on the Mac |
| `--place ovh`, Mac at load 19.7 | `ovh: asked for (--place ovh; load 2.5/24, here load 19.7/12)` | on OVH: started 2.2 s after the decision, ran 113 s, **the same 3 failures**: ffmpeg 9.0 from `[place] path` (with OVH's own 8.0.1 there were 5) |
| `--place here`, Mac at load 11.2 | `edos-macbook: stays: --place here` | on the Mac: 162 s, as the Mac's load climbed to 78; the same 3 failures |

Each side's history.jsonl gained the runs with `"place":"studio-test"` and their load, OVH's with `"from":"edos-macbook"`. The first run's "for its 1.0" is the test install's empty work.json; the Mac's own has the suite at 9.2 cores.

## Switching it on

The order matters, because a lease without placement refuses an unknown key, the machine config and a `lease.toml`'s recipes alike: `docs/l9.md`, "Placement". First reinstall both machines. Then add OVH's `[place] path` and the Mac's `[place] peers`. Only then may academy's `lease.toml` gain `[place.studio-test]`. To switch it off, delete the Mac's `[place]` lines.
