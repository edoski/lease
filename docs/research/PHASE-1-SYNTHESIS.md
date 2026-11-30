# Phase 1 synthesis (30 Nov 2026)

Goal: the ideal first-principles architecture for `lease`, a machine-level, project-agnostic tool through which agents request, use and release reserved computation. See `SHARPENED-BRIEF.md`. The four lanes' reports are in this folder (`lane-A-scope.md`, `lane-B-core.md`, `lane-C-platforms.md`, `lane-D-production.md`).

## Scope (lane A; bar: at least 3 sessions on at least 3 days, real harm, and fixable only by a machine-wide owner record or out-of-agent supervision)

- **Core primitives:**
  - a process tree, tracked by an inherited marker, since a process group alone misses Playwright's Chrome;
  - system-chosen ports, with a check that each listener is really the lease's own;
  - lease-owned folders: temp, data and a short socket path;
  - owners and graded release (stop, shed, delete);
  - one opt-in quiet slot, plus the machine load stamped on every result.
- **Providers, outside the core:** Docker and VMs, and Postgres.
- **Recipes, one per repo:** eve, gtm, the practice host, logbook environments and the amoreg-check demo.
- **Out:**
  - a browser kind, warm browsers and Playwright pins;
  - the tool-cache API, views and a standalone scratch kind;
  - disk-pressure reclaim;
  - the heavy and start queues;
  - default memory caps on the Mac;
  - the Docker socket proxy;
  - public links, which are just supervised processes.

## Core model (lane B)

- **Owners:** Kubernetes-style owner references. A lease stays alive while its owner or any of its holders is live. The owner's state decides the outcome: active keeps, dormant sheds, ended deletes, unknown keeps. A paused owner, for example one waiting on a usage limit, counts as alive because its record is still open; no heartbeats.
- **The owner as seen by the core:** an opaque name in `LEASE_OWNER`. T3 is a separate plug-in process that reports owner states. The core has two owners of its own: a process, and a single `lease run` call. A lease with no owner set lives for one command only.
- **Recipes:** a versioned data file in each repo, frozen into the lease when it starts. Only a few built-in steps ever touch the machine. Teardown never runs repo code.
- **Crash safety:** every object is labelled with its lease from the moment it is created, and destroyed only after a check that it is still the same object. After a crash, `lease` compares the world with its log and settles each difference.
- **Language:** Go, single writer. Targets: at most 20 ms added to an acquire, 5 ms per hook call, and zero idle wakeups.
- **Proof:** the core is a pure state machine, tested by deterministic simulation with seeded faults, checking the invariants at every step.

## Platforms (lane C)

- One core, with about 11 OS-specific operations.
  - **Linux:** a systemd unit per leased process, with cgroup limits and an exact kill.
  - **Mac:** a LaunchAgent supervisor. There is no hard memory cap on macOS, so `lease` can only refuse work up front or kill a process that has grown too big.
- **T3 on Linux stops each agent's systemd scope when its session ends,** and stops the whole agents slice when the server starts (read in T3's code). So `lease` must start every leased process from its own unit.
- **The OVH box** runs Ubuntu 26.04 on kernel 7.0, with 12 cores and 32 GB. The kernel killed processes for lack of memory on 23 and 24 Nov, and one episode needed a reboot. Nothing started outside T3's agent group has a memory cap.
  - Probably no copy-on-write clones, though the filesystem type is unconfirmed.
  - Unknown: the filesystem type, whether `edo` can use Docker without sudo, and the size of the `/tmp` quota.

## Production (lane D)

- **The Academy split is not required, and not worth it now.** Production needs about 3,900 lines of eve's own machinery under any option.
- **The real constraint is the cloud fixer.** It runs eve's sandbox without `lease`, not pinned to any eve commit, and with two sandboxes at once. So eve's sandbox must keep working standalone.
- **The end state:** eve takes its ports, its state folder and its memory budget from whoever starts it, and 637 lines of agent-only guards move from eve into `lease`.
- **Optional production gains**, separate from `lease`:
  - no instance 0 in Academy production, saving 0.6 to 0.9 GB and about $6 to $9 a month;
  - fixed container ports.
- **Parity harness:** a local Railway-like container, the same learner sessions replayed, the lifecycle scripted, three runs each.
