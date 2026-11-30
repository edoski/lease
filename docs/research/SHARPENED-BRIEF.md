# `lease`, the ideal shape: shared brief (Edo, 30 Nov 2026)

## Goal

Find the long-term ideal architecture for `lease`, designed from first principles. `lease` is a machine-level tool through which agents, and only agents, request, use and release reserved computation on one machine. It takes resource management off agents' minds and standardises how they get resources, in one clean facade, with no hand-rolled scripts, and it guarantees cleanup once the owner is done. Many agents use it at once.

## Edo's answers (30 Nov, binding)

- **Agents only.** No human ever uses `lease` by hand. Design every surface for agents running alone and in parallel.
- **A layer below the agent tools.** `lease` lives at the level of machine resources, not at the level of T3 or any agent provider. T3 threads must be supported first-class, because 100% of Edo's agent work runs in T3, but the core must not be coupled to T3.
- **Project-agnostic.** The core knows nothing about any project or any kind of project. eve and gtm are both Amoreg repos, so no Amoreg-shaped assumption is allowed either. Project knowledge lives in each project's repo, as a recipe `lease` follows.
- **Scope comes from evidence.** `lease` covers the resource failures agents demonstrably and repeatedly hit in Edo's transcripts (leaks, orphans, kills of others' things, collisions, overload, VMs, databases…). A kind with no recurring measured failure behind it is out. `lease` can be extended later. No scope creep.
- **Lightweight, fast and algorithmically correct.** `lease` must never slow agents down compared with doing it themselves. Agents get exactly what they ask for (kind, version, size), with nothing missing, wrong or undersized. It must liberate agents, never constrain them in the wrong way.
- **Platforms:** macOS (Edo's MacBook) and Linux (Edo's OVH bare-metal box). Same protocol and same agent-facing commands on both, with the plumbing adapted to each OS. No Windows. The OVH box is managed 100% by agents, and Edo reaches it only through T3.
- **Production is untouched.** `lease` never runs inside Railway, the Academy, or the cloud fixer (Railway's on-demand machines, run by Hawk). Whatever direction we take, Railway, the Academy and the cloud fixer must run, function and behave exactly as today. Changes under their hood are allowed only if they stay behaviour-identical, or are proven better (cheaper, more efficient, simpler). Be especially careful with Railway, where production lives.
- **Academy split (practice host out of eve's sandbox tooling):** only if the optimal `lease` architecture truly requires it. Investigate it deeply, and Edo decides before it enters the plan.
- **Private tool built as if public:** no Amoreg names in the core.

## Raw material

- `L=/private/tmp/claude-501/-Users-edo--t3-scratch-2026-11-29-on-edo-s-mac-colima-bb163478/738c977e-b776-4523-aa2d-e0b9f790fa07/scratchpad/lease-research`
  - `$L/REPORT.md`, `$L/findings/*.md`: the 29 Nov evidence (6,422 transcripts mined, 10 areas, prior art). `$L/index/` (`sessions.tsv`, `snippets/<category>.jsonl`): the raw index for recounting.
  - `$L/designs/lease-design.md`: the current v1 design (`lease` wraps the repos' sandbox tools). `$L/plan-exec/shape-1.md`, `shape-2.md`, `shape-3.md`, `review.md`, `grounding.md` if present: the three boundary shapes and their review. This is the baseline to beat, not a constraint.
- Repos (read only; use `git show origin/<branch>:<path>` and `git grep`, never check out or modify): `~/dev/amoreg/amoreg-eve` (trunk `dev`; sandbox and practice host in `apps/server/scripts/sandbox/`), `~/dev/amoreg/amoreg-gtm`, `~/dev/amoreg/amoreg-academy` (Railway deploy: `deploy.sh`, `stack-up.sh`, the pinned `EVE_SHA`), `~/dev/amoreg/amoreg-check`, the logbook skill at `~/.claude/skills/logbook`.
- Edo's other projects in `~/dev` (vera, pronta, strillone, raccolta, filochiaro, web, python, java, t3-claude-pool…).
- In-flight team work touching eve's sandbox code (last 14 days): `/private/tmp/claude-501/-Users-edo--t3-scratch-2026-11-29-on-edo-s-mac-colima-bb163478/2fc1dd32-49c5-458d-8592-9999afb0205f/scratchpad/lease-ideal/team-radar-eve.txt` (branches such as `fixer/sandbox-levers`, `t3/academy-railway-resource-audit`, `t3/daedalus-ovh-recording-trial`).
- Transcripts: `~/.claude*/projects/<project>/<session>.jsonl`. Use `rg`, `jq` or `python3 -I`; never print a whole transcript. Skip paths containing `colima-bb163478`.

## Fences

- Read only. Do not start, stop, kill or delete any process, container, VM, database or file. Write only inside your lane's output file under `/private/tmp/claude-501/-Users-edo--t3-scratch-2026-11-29-on-edo-s-mac-colima-bb163478/2fc1dd32-49c5-458d-8592-9999afb0205f/scratchpad/lease-ideal/`.
- No remote hosts: never ssh to, or run anything on, the OVH box, Railway or the cloud fixer. Learn about them from code, configs, docs and T3 thread history only.
- No subagents of your own.
- Label every claim measured (you counted or read it), inferred, or guess. Quote at most a line or two per piece of evidence.

## Output

One markdown file per lane, `lane-<letter>-<name>.md`, in the folder above. End with a section `## For the architects`: the 5 to 10 facts or constraints the design must respect, each one line. Reply in 25 lines or fewer: path, top findings, open questions for Edo.

## Edo's later rulings (30 Nov, binding)

- **Clean break, no legacy.** `lease` carries no legacy shims and no backwards compatibility with v1, with earlier designs or with old repo tooling, wherever the change is safe and touches only Edo's developer work. It must never touch Amoreg's clients or production.
- **Every lifecycle hook is generic.** Any per-project behaviour, such as a graceful stop before a kill, a resume or a readiness check, is declared in the project's recipe through the generic adapter interface. The core never contains eve-, gtm- or Amoreg-specific logic.
- **On demand, the boat.dev philosophy.** Start each resource only when an agent actually needs it and stop it when none does, shared resources included (the Docker VM, Postgres toolchains, templates). Do not literally give each lease its own VM.
- **No machine-wide memory-cap logic** unless proven necessary.
- **The core is written in Go.** The GitHub repo is `edoski/lease` (private); the local checkout is `~/dev/lease`, which is also a T3 project.
- **Postgres comes only from each machine's own packages,** with pgvector (Homebrew 17 on the Mac, apt 17 on OVH). Never built from source, and never in Docker for eve's test databases. CI stays on 16 for now; aligning it with production is a later eve cleanup.
- **Full handover, coupled the right way round.** eve's and gtm's sandboxes stop managing resources themselves and use `lease`'s core primitives as thin clients, coupled as minimally and cleanly as possible. None of their code enters `lease`; the core stays project-agnostic.
- **Production changes need a clean fit.** Academy, Railway and production changes are approved only if they fit cleanly and orthodoxly into the existing setup and reduce cost or problems, or at least leave everything unchanged. Default: `lease` does not run in production. The practice host keeps the minimal mechanism it runs today, separated from the dev sandbox. The cloud fixer may run `lease` once proven.
- **Two officially supported eve paths (Edo, 30 Nov).** On agent machines, eve takes every resource from `lease`. Its own resource mechanism stays, as an officially supported, documented and tested path, for Academy production, the cloud fixer and lease-less laptops. Supported means its own tests and the parity and fixer gates run on every change; it is never a legacy leftover.
- **gtm's sandbox is agent-only.** Delete gtm's own resource mechanism; gtm's sandbox becomes a pure `lease` client.
- **A T3 thread's resources end when the thread is settled,** not when it is archived (T3 tracks the two separately). A reopened settled thread rebuilds from templates.
