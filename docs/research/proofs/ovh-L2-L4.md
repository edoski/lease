# OVH. fsync on the real NVMe (L2) and `ListenerOf` over `sock_diag` at the box's real TCP rows (L4) (measured, 30 Nov 2026 21:19–21:26)

**Questions.**
- L2's riskiest assumption: a ready `get` needs no fsync and a destructive effect one, on OVH's NVMe as on APFS. What does one fsync cost there?
- L4's riskiest assumption, the open leg of P1: `ListenerOf` over `sock_diag` stays at or under 2 ms p50 at OVH's real TCP row count.

**Verdict.**
- **L2: VERIFIED.** One journal append plus `Sync()` costs 4.19–4.22 ms p50 and 5.3–8.3 ms p99 on OVH. That is a little cheaper than APFS (5 ms p50, 12 ms p99, E4-mac), so the design's "one fsync per destructive effect" carries over unchanged. The rejected design, one atomic file per lease, costs 8.3 ms p50 there, up to 22.8 ms p99, with 0.32% of replaces over 20 ms. OVH agrees with E4-mac's case for the journal (fork 4).
- **L4: VERIFIED.** `sock_diag` gives 0.743–0.805 ms p50 and 1.00–1.34 ms p99 at 100–130 machine TCP rows, with 0 errors in 10,000 calls. The `/proc/net/tcp` method takes 3.8–4.2 ms p50 at the same rows, so on OVH it fails the 2 ms bar even on a near-empty table.

## Machine

- OVH box: 24 cores, 31 GB, kernel 7.0.0-44-generic. During the runs other agents' work held the 1-minute load at 3.4–7.1 and used 9–15 GB.
- Disk under `~`: `/dev/md3`, ext4 (`rw,relatime,stripe=256`), **RAID0** (512k chunks) over `nvme0n1p3` and `nvme1n1p3`. `/tmp` and `/dev/shm` are tmpfs.
- Drives: 2 × **Samsung MZVL2512HCJQ-00B07** (PM9A1, 512 GB, OEM client line), firmware GXA7802Q, PCIe.
- **Volatile write cache: yes.** `/sys/block/nvme{0,1}n1/queue/write_cache` reads `write back` on both. The kernel shows that when the controller sets the VWC bit, so every fsync ends in a real device flush. `queue/fua` is 1.
- **Power-loss protection: not reported.** `nvme id-ctrl` was not available without sudo: nvme-cli is not installed and `/dev/nvme0` is root-only. The PM9A1 is a client drive, and Samsung lists no PLP for that line (from the model, not measured). The flush timings fit that: `fdatasync` on a preallocated file costs 1.3 ms, where drives with PLP usually acknowledge a flush in tens of µs (inferred).
- Go 1.26.11 linux/amd64, installed user-local in `~/.local/go`, where `os.File.Sync` is `fsync(2)`. Binaries built static (`CGO_ENABLED=0`).

## L2. fsync (E4 rerun)

**Probe.**
- `tools/ovh-e4/main.go`. The original `linux-tools/e4/main.go` was never committed, so this rebuilds it from E4-linux.md's description: 1,000 iterations per run. Each one opens `lease.json.tmp`, writes 1,024 bytes (different each time), times `f.Sync()` alone, closes the file, renames it over `lease.json`, then times `Sync()` on the directory. "Whole replace" runs from the open to the directory sync. At the end it checks that the last content is on disk under the target name: `true` in every run.
- `tools/ovh-e4/main.go <dir> append` is the design's own write. It appends 200 bytes to one open log and times `Sync()`, as E4-mac's `appendbench` does. E4-linux had no such mode.
- Run as `e4 ~/.lx/e4/data`, on the ext4 disk, not on `/tmp`. Runs 1–10 ran back to back. Runs 11–15 each waited first for the 1-minute load to fall under 6 (none had to wait). Before and after every run: `uptime`, `free -g`, and the sectors both NVMe drives wrote (`/proc/diskstats`). Raw log: `tools/ovh-e4/runs.txt`.
- Controls: `pg_test_fsync -s 3` (`/usr/lib/postgresql/17/bin/pg_test_fsync`) on the same disk, and the same binary on tmpfs (`/dev/shm`, 3 runs).

**Results (measured, ms).**

| Run | 1-min load before → after | file Sync p50 / p99 / max | dir Sync p50 / p99 / max | whole replace p50 / p99 / max | replaces > 20 ms |
|---|---|---|---|---|---|
| 1 | 4.84 → 4.71 | 4.15 / 5.15 / 7.5 | 4.15 / 6.17 / 8.6 | 8.38 / 11.67 / 13.7 | 0 |
| 2 | 4.71 → 5.40 | 4.17 / 13.10 / 24.2 | 4.16 / 13.10 / 16.6 | 8.41 / 22.83 / 30.3 | 22 |
| 3 | 5.40 → 5.45 | 4.15 / 9.23 / 10.6 | 4.15 / 9.35 / 11.6 | 8.38 / 17.00 / 21.5 | 2 |
| 4 | 5.45 → 5.30 | 4.21 / 9.42 / 14.2 | 4.19 / 9.49 / 13.5 | 8.83 / 18.10 / 20.9 | 2 |
| 5 | **5.30 → 7.13, excluded** | 7.70 / 15.94 / 26.6 | 8.17 / 16.37 / 33.3 | 15.81 / 31.01 / 45.7 | 209 |
| 6 | **7.13 → 6.51, excluded** | 7.27 / 10.25 / 14.9 | 8.18 / 10.45 / 16.4 | 15.51 / 19.82 / 30.2 | 10 |
| 7 | 6.51 → 6.55 | 4.15 / 8.48 / 12.5 | 4.15 / 8.47 / 11.4 | 8.30 / 16.94 / 17.8 | 0 |
| 8 | 6.55 → 6.23 | 4.15 / 5.93 / 8.5 | 4.14 / 5.58 / 8.5 | 7.50 / 11.21 / 14.6 | 0 |
| 9 | 6.23 → 5.73 | 4.54 / 11.10 / 24.0 | 4.19 / 9.91 / 24.6 | 9.43 / 20.34 / 30.8 | 11 |
| 10 | 5.73 → 5.39 | 4.14 / 7.58 / 24.8 | 4.14 / 7.90 / 8.8 | 8.03 / 14.98 / 29.1 | 1 |
| 11 (gated) | 4.52 → 4.48 | 4.16 / 7.52 / 10.4 | 4.14 / 7.92 / 9.4 | 8.26 / 12.16 / 19.1 | 0 |
| 12 (gated) | 4.48 → 4.25 | 4.15 / 5.54 / 8.0 | 4.14 / 6.11 / 9.1 | 8.34 / 11.42 / 14.2 | 0 |
| 13 (gated) | 4.25 → 4.14 | 4.20 / 7.47 / 25.3 | 4.16 / 7.69 / 24.5 | 8.47 / 14.91 / 32.0 | 4 |
| 14 (gated) | 4.14 → 3.96 | 4.14 / 5.14 / 9.2 | 4.13 / 4.70 / 8.4 | 8.30 / 9.43 / 17.8 | 0 |
| 15 (gated) | 3.96 → 3.97 | 4.14 / 4.53 / 7.0 | 4.11 / 4.37 / 7.9 | 8.27 / 8.91 / 11.3 | 0 |

**Exclusions.** During run 5 the 1-minute load rose from 5.30 to 7.13, the only rise over 1.0 in any run, and memory in use went from 11 to 13 GB. Another agent had started work. Run 5's p50 doubled for every step, and run 6, which started at that peak, stayed doubled. The rule was set after seeing them, so the gated runs 11–15 were added, as E4-linux did. All five gated runs match the kept back-to-back runs.

Over the 13 kept runs (1–4, 7–15), **whole replace: p50 7.50–9.43 ms (median 8.34), p99 8.9–22.8 ms (median 14.9), max 11.3–32.0 ms.** 42 of 13,000 replaces (0.32%) took over 20 ms, and 6 of 13 runs had at least one. **File `Sync` alone: p50 4.14–4.54 ms**, and directory `Sync` 4.11–4.19 ms.

**Journal append + `Sync()` (the design's write), 3 runs, load 3.9–5.1:**

| Run | p50 | p99 | max | > 20 ms |
|---|---|---|---|---|
| 1 | 4.22 ms | 8.28 ms | 25.3 ms | 1 |
| 2 | 4.19 ms | 5.32 ms | 8.3 ms | 0 |
| 3 | 4.20 ms | 7.91 ms | 12.3 ms | 0 |

**Controls.**
- `pg_test_fsync -s 3`, one 8 kB write: `fsync` 4,207 µs/op, `fdatasync` 1,300 µs/op, `open_datasync` 3,729 µs/op, `open_sync` 4,148 µs/op. Write without sync: 1 µs.
- tmpfs: whole replace p50 0.025–0.028 ms, max 0.093 ms, 0 over 20 ms in 3,000. CPU scheduling causes neither the 4 ms floor nor the tails; both come from the disk path.

**Reading.**
- One fsync on OVH costs about 4.2 ms at p50, whatever the write: a new file, a directory, or a log append. E4-linux's VM got 0.1–0.3 ms, about 20 times less, which confirms that its virtual disk never flushed a real device.
- `fdatasync` on a preallocated file costs 1.3 ms against 4.2 ms for `fsync`. So the device flush alone is about 1.3 ms. The other 3 ms are probably ext4's journal commit (jbd2 writes and flushes its commit block), which `fsync` forces for the metadata change (inferred). On RAID0 a flush also waits for both drives (inferred). A log preallocated with `fallocate` and synced with `fdatasync` could get near 1.3 ms. This is optional for L2: the design does not need it.
- The tails probably come from other agents' writes on the same disks. 37 of the 42 slow replaces fell in runs 2, 3, 4 and 9, where the drives wrote 187–400 MiB during the run. The quiet runs 1, 8, 10 and 14 wrote 86–98 MiB, which is about our own share. Runs 7 and 12 wrote as much as the slow runs and had no slow replace, so this is a pattern, not a proof (inferred).
- In the design's terms, a ready `get` pays nothing (no fsync on that path), and a destructive effect or a new driver object pays one fsync: 4.2 ms p50 and 5–8 ms p99 on OVH, against 5 and 12 ms on APFS. The atomic-file alternative pays two per write: 8.3 ms p50, and a p99 that crosses 20 ms in 2 of 13 kept runs.

**What this excludes.**
- Power loss. Nothing here proves the drive keeps flushed data through a power cut. The tool only checks that the content reached the file under its final name.
- Load. Other agents kept running throughout. A quiet box would likely tighten the tails, not the 4.2 ms floor (the gated runs at load ~4 have the same p50).
- Only ext4 on md RAID0 with this mount was measured: no other filesystem, mount option or I/O scheduler.

## L4. `ListenerOf` over `sock_diag` (P1 on OVH)

**Probe.**
- `tools/p1-linux` unchanged from P1: `main.go` plus `diag.go`, built static. `members_linux.py` makes 31 members shaped like eve's sandbox: 10 listeners, each holding 7 sockets (1 listening, 3 loopback connections with both ends), and 21 sleepers. 10 ports.
- `proc` and `diag` interleaved, 5 repetitions of 1,000 calls each, with every answer checked against the expected pid.
- **No noise process.** The rows are the box's own TCP sockets plus the members' 70. `ss -s` and the `/proc/net/tcp{,6}` line counts were taken before and after.
- Two member sets. Set 1 was launched from the tool's shell, and each member inherited one extra non-TCP socket from it, so 101 sockets were read per call, which can only add cost. Set 2 was launched from a subshell and had 70 sockets, as in P1. Raw log: `tools/p1-linux/runs-ovh.txt`.

**Row count (measured).**
- `/proc/net/tcp` + `tcp6`: 101–103 rows (set 1) and 107–130 rows (set 2), the members' included.
- `ss -s`, `TCP:` line: 945 → 1,050 (set 1), 1,187 → 712 (set 2). Almost all of these are `closed`: 616–1,090 unhashed sockets, which neither method reads. Established 74–79, timewait 0–33. In the transport table: TCP 101–102 (IPv4 90–91, IPv6 11).

**Results (measured).**

| Set | Machine rows | `proc` p50 | `proc` p99 | `diag` p50 | `diag` p99 | `diag` max | errors |
|---|---|---|---|---|---|---|---|
| 1 (101 sockets/call) | 101–103 | 3.93–4.15 ms | 5.24–6.09 ms | 0.771–0.805 ms | 1.18–1.34 ms | ≤ 4.0 ms | 0 / 10,000 |
| 2 (70 sockets/call) | 100–121 | 3.79–4.02 ms | 4.76–5.40 ms | 0.743–0.781 ms | 1.00–1.18 ms | ≤ 4.2 ms | 0 / 10,000 |

- `diag` reads 22–23 listening rows per call (both families), whatever the machine's connection count.
- 1-minute load 3.4–4.3, memory in use 14–15 GB.

**Breakdown over set 2's members** (1,000 calls each, 3 passes, an ad-hoc harness around the same functions):
- `/proc/<pid>/fd` readlinks alone: 0.70–0.74 ms p50.
- One `sock_diag` LISTEN dump per family alone: 0.050–0.058 ms p50.
- `/proc/net/tcp{,6}` parse alone: 3.07–3.12 ms p50.

**Reading.**
- **Limiter for `diag`:** the per-member fd scan, about 90% of the check: 31 directory listings and a readlink for every fd (about 160, not only the 70 sockets). The kernel dump takes 0.05 ms. P1's VM ran the whole check in 0.26 ms, so these `/proc` syscalls cost roughly 3 times more on this box (inferred; the cause was not profiled).
- **Limiter for `proc`:** reading `/proc/net/tcp` walks every bucket of the established hash, and this box has `net.ipv4.tcp_ehash_entries = 262144`, sized from its RAM. So the cost has a floor of about 3 ms before any rows (inferred: 3.1 ms at ~100 rows here, against 0.70 ms at 75 rows in P1's smaller VM). On OVH the method §6 first named fails at any row count.
- **Share of the budget:** 0.76 ms is 7.6% of a 10 ms ready `get` p50.

**What this excludes.**
- High row counts on OVH. The box held only about 100 rows, so the claim that `diag` stays flat as connections grow rests on P1's VM run (0.26–0.34 ms up to 12,389 rows) and on the dump returning only listeners (22 rows here). It was not repeated at thousands of rows on OVH.
- Real eve members. These were synthetic members with eve's shape; a real sandbox's fd counts may differ, and the readlink cost scales with them.
- Other agents' load, as in L2: it was present and not controlled.

## Design consequence

- §3 Storage: replace "OVH's NVMe flush is unmeasured" with the OVH number, one fsync 4.2 ms p50 and 5–8 ms p99. L2 builds as designed.
- §6 stands: Linux `ListenerOf` uses `sock_diag`. On OVH `/proc/net/tcp` is ruled out outright, not just past 5,000 rows.
- I8 stays on every reuse (§4.3): 0.76 ms p50 is under the 2 ms bar.

Cleanup: `~/.lx` (data dirs, the `e4`, `p1` and breakdown binaries, the members' files) and `/dev/shm/lx-e4` removed; no member process left. `~/.local/go` (Go 1.26.11) stays for unit L4. `~/scratch-lease` stays.
