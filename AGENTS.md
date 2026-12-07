# lease: rules for agents working on this repo

`lease` is a machine-level, project-agnostic tool through which agents, and only agents, request, use and release reserved computation on one machine: Edo's MacBook (macOS) and his OVH box (Linux). It takes resource management off agents' minds, and guarantees that nothing in use is destroyed and nothing leaks once its owner is done.

Binding rulings from Edo (30 Nov 2026):

- **Agents only.** No human surface.
- **Below the agent tools.** The core knows machine resources and opaque owners. T3 is first-class, through an owner plug-in, never in the core.
- **Project-agnostic.** No project, company or provider names in the core. Per-project behaviour (start, readiness, graceful stop, resume) is declared in each repo's recipe through the generic adapter interface.
- **Scope from evidence.** Manage only resource kinds whose recurring failures are shown in the transcript evidence (`docs/research/lane-A-scope.md`). Extend later, never speculatively.
- **On demand.** Start each resource only when an agent needs it and stop it when none does, shared ones included. No timers unless proven necessary; owner events decide.
- **Lightweight, fast, exact.** Never slower than an agent doing it by hand. Agents get exactly the kind, version and size they ask for, or a refusal, never a substitute.
- **Clean break.** No legacy shims, no backwards compatibility with earlier designs or old repo tooling, as long as the change is safe and confined to Edo's developer work.
- **Production is untouched.** Railway, the Academy and the cloud fixer behave exactly as today unless a change is proven better. `lease` never runs there.
- **Memory: a floor on admission, no caps** (Edo, 4 Dec 2026, replacing "no machine-wide memory-cap logic"). New work from outside every running call's tree waits while the machine's available memory is below a floor (design §4.4, I21). Everything `lease` starts runs at a higher OOM score than the agents, an absolute value (design §6). Nothing caps memory, and nothing running is stopped for it.
- **Go,** one static binary, for macOS and Linux.
- **System-agnostic core, native engines underneath.** Linux containers come from Apple `container` on macOS (one small VM per container, nothing idle) and from native Docker on Linux, behind one agent-facing kind. Measured basis: `docs/research/` (runtime measurements, 30 Nov).
- **Postgres** comes only from each machine's packages, with pgvector: Homebrew 17 on the Mac, apt 17 on Linux.
- **Repos are thin clients.** Project sandboxes (eve, gtm, …) use `lease`'s core primitives through a minimal, versioned interface. No project code ever enters `lease`.
- **Production only on a clean fit.** Academy, Railway and production change only where it fits cleanly and orthodoxly and reduces cost or problems, or at least leaves everything unchanged. `lease` does not run in production. The cloud fixer does not run it either: it can't fit cleanly there (design §9.3). eve's own resource mechanism stays as an officially supported, tested path for production, the fixer and lease-less laptops.
- **gtm's sandbox is agent-only** and becomes a pure `lease` client.
- **A T3 thread's resources end when the thread is settled.**
- **Missing access goes to Edo, never around him** (1 Dec 2026). When `lease`, or a process it starts, is refused or shown less by the OS (a privacy filter, a permission, a sandbox, a signing rule), stop and tell Edo what is refused, the evidence, and the one setting or grant that would allow it. Never build a workaround that reads the same thing another way. Example: on macOS 27, processes descending from a self-signed or Apple Development-signed binary see an empty `netstat` connection list, while Apple's and notarized binaries see all of it (measured 1 Dec).
- **Parallel by default; queue only when it is faster.** Admission never serialises work by rule or by slot count. Work waits only when evidence shows that running it now would make the waiting work finish later than queuing it: memory overcommit that swaps or kills, a single hardware unit (an encoder), or a timing measurement that needs a quiet machine. Anything else runs at once, even on a busy machine (Edo, 3 Dec 2026).
