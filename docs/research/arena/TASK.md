# Arena task: design the ideal `lease`

Goal: the long-term ideal architecture for `lease`, a machine-level, project-agnostic tool through which agents, and only agents, request, use and release reserved computation on one machine (Edo's MacBook and his Linux OVH box). You are one of three independent architects. Design the whole thing from first principles.

## Read first (all in `/private/tmp/claude-501/-Users-edo--t3-scratch-2026-11-29-on-edo-s-mac-colima-bb163478/2fc1dd32-49c5-458d-8592-9999afb0205f/scratchpad/lease-ideal/`)

- `SHARPENED-BRIEF.md`: the goal and Edo's binding answers.
- `PHASE-1-SYNTHESIS.md`, then the four lane reports `lane-A-scope.md`, `lane-B-core.md`, `lane-C-platforms.md` and `lane-D-production.md`. These are evidence and recommendations, not orders. Disagree where you have a better argument, and say why.
- The current v1 design, as the baseline to beat: `/private/tmp/claude-501/-Users-edo--t3-scratch-2026-11-29-on-edo-s-mac-colima-bb163478/738c977e-b776-4523-aa2d-e0b9f790fa07/scratchpad/lease-research/designs/lease-design.md`. Read selectively; it is 234 KB.

## Edo's decisions since the brief (binding)

- **The core is written in Go.**
- **No machine-wide memory-capping logic** unless it is proven necessary. Edo does not want `lease` overcomplicated. Note one fact from lane C: on Linux, processes `lease` starts leave T3's agent slice, which has a memory cap. If your design moves processes out of a capped group, say exactly what protection is lost and what the cheapest proof of need would be. Do not add cap logic by default.
- **The Academy split is not part of the plan.** Production (Railway, the Academy, the academy-dev droplet) and the cloud fixer (Railway's on-demand machines, run by a triage bot) must behave exactly as today, and eve's sandbox must keep working without `lease`.
- **Agents only.** No human surface.
- **Project-agnostic, and below the agent tools.** The core contains no project, company, T3 or agent-provider names. T3 support is first-class, through a plug-in.
- **Scope is what lane A's evidence supports.** Add nothing else, and if you cut something lane A kept, argue it.
- **Lightweight and exact.** Never slower than an agent doing it by hand. Agents get exactly the kind, version and size they ask for.
- Facts about the OVH box that are still unknown (its filesystem, Docker access, the `/tmp` quota) are being checked now. Design so that each one is a configuration choice, not an architectural fork.

## Produce

Your folder: `arena/candidate-<N>/` (N is in your kickoff). Write `design.md` there, with:

1. **The shape on one page:** components, what runs where, and a diagram.
2. **Core data model,** as Go types: lease, owner, holder, resource, the state machines. Make illegal states unrepresentable.
3. **Invariants,** numbered and precise. Each one says how the design guarantees it and how a deterministic simulation checks it.
4. **The agent interface:** every command, with exact output lines and error lines, and the token and latency cost of each.
5. **The three plug-in contracts,** each versioned:
   - **providers:** Docker/VM and Postgres;
   - **project recipes:** a file in each repo, frozen into the lease when it starts, so old commits keep working;
   - **owner sources:** T3 first, plus the built-in fallbacks.
   For each, say where it runs and why.
6. **The platform interface:** the minimal OS-specific operations, implemented once for macOS and once for Linux. Include what T3's systemd scopes on Linux force.
7. **Worked examples:**
   - recipes for eve and gtm;
   - a recipe for one of Edo's personal projects in `~/dev` (pick one that needs a database or a server, and read its repo);
   - a recipe for one public open-source stack you did not design for, such as a Rails app with Postgres and Redis, or a Django app with Celery.
   For each, count the lines and confirm zero core changes.
8. **Mapping to evidence:** every in-scope failure class in lane A, and the mechanism that prevents it. Name anything left unprevented.
9. **Migration:**
   - from today's state (eve's and gtm's sandbox tools, the logbook's environments, hand-made resources) to the end state;
   - what changes in eve and gtm, and how production and the fixer stay identical;
   - the order of units, each with its check.
10. **Size:** the core's estimated lines of code, its number of concepts, and a comparison with v1.
11. **Risks and open questions,** including those only Edo can answer.
12. **Rationale:** the alternatives you considered and rejected, and why.

Fences: read only, apart from your own folder. Run nothing that starts, stops or deletes a process, container, VM or database. No remote hosts. No subagents. Label claims measured, inferred or guess.

Reply in 20 lines or fewer: your path, your shape in five lines, and your three boldest choices.
