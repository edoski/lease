# OVH box facts (measured 30 Nov 2026 by a read-only T3 thread on the box)

- **Disk:** ext4 root on RAID across two NVMe drives (`/dev/md3`), with 787 GB free. `/home` and `/var/lib/docker` are on the same filesystem. **No copy-on-write clones:** `cp --reflink=always` fails.
- **/tmp:** tmpfs, 16 GB (50% of RAM), mounted with `usrquota` but no default limit set; `quota` is not installed.
- **Docker:** 29.10.0, `overlayfs` storage, systemd cgroup driver, cgroup v2. User `edo` is in the `docker` group, so `docker ps` works without sudo.
- **systemd:** 259, `Linger=yes`. The user manager has the `cpu`, `memory` and `pids` controllers delegated (not `io` or `cpuset`). `systemd-run --user --scope` works.
- **T3's cgroups:**
  - `app-t3code.slice`: `CPUWeight=10`, no memory cap.
  - `app-t3code-agents.slice`: `MemoryHigh` about 25.2 GiB, `MemoryMax` about 27.2 GiB.
  - Each agent's shell runs in its own `t3code-claude-*.scope` inside that slice.
- **Kernel and hardware:** ephemeral ports 32768 to 60999. `/dev/kvm` exists, but `edo` has no access to it (not in the `kvm` group). `ulimit -n` is 524288. 24 CPUs and 31 GB RAM. The 1 GiB of swap is full.
- **Tools:** no Go. Node v24.22.3. PostgreSQL 17.12 only, with pgvector 0.8.7, from apt in `/usr/lib/postgresql/17/bin`; the `17 main` cluster is down. No Colima, Lima or QEMU. google-chrome 158, and Playwright browsers in `~/.cache/ms-playwright`.
- **OOM kills:** 38 between 22 and 25 Nov (the journal starts on 22 Nov), none since the 25 Nov boot.
  - By process: 19 `claude`, 11 `MainThread`, 5 `tsgo`, 1 each `next-server`, `ffmpeg` and `bun`.
  - 5 hit a scope's own limit (`r2h-base*.scope`); 33 were machine-wide.
  - systemd-oomd is not installed.
- **Left running now:** only T3's own units, one Chromium scope and the preview browser. No stray agent services.
