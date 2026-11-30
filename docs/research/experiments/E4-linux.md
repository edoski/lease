# E4-linux. fsync cost on ext4 **inside a VM disk** (measured, 30 Nov 2026 13:42–13:47)

**This is a VM disk, not OVH's NVMe.** Lima VM `lease-exp-linux` (vz, Apple Virtualization.framework) on Edo's Mac: Ubuntu 26.04.1, kernel 7.0.0-34, ext4 on `/dev/vda1` (`rw,relatime,discard,commit=30`), virtio queue `write back`, `fua 0`. The guest's flush becomes I/O on a raw image file in the Mac's APFS. Go 1.26.8 linux/arm64, where `os.File.Sync` is `fsync(2)`.
Load: Mac 1-minute load 14.2 to 30.6, memory free 87 to 88%. VM load 0.02 to 1.02 (`linux-tools/hostload.sh` around every run; raw logs in `linux-tools/out/e4-*.txt`).

## Commands

- `linux-tools/e4/main.go`, built in the VM to `~/.lx/e4-linux/e4` and run as `e4 ~/.lx/e4-linux/data`. 1000 iterations per run. Each opens `lease.json.tmp`, writes 1024 bytes (different each time), times `f.Sync()` alone, closes it, renames it over `lease.json`, then times `Sync()` on the directory. "Whole replace" covers open to directory sync. It checks that the last content is on disk under the target name: `true` in every run.
- Runs 1–5 back to back. Runs 6–10 each wait first (`linux-tools/gate.sh`) for the Mac's 1-minute load to fall under 24.
- Controls: `pg_test_fsync -s 3` on the same disk, and the same binary on tmpfs (`/dev/shm`, 3 runs).

## Results (measured, ms)

| Run | Mac load (1 min) | file Sync p50 / p99 / max | dir Sync p50 / p99 / max | whole replace p50 / p99 / max | replaces > 20 ms |
|---|---|---|---|---|---|
| 1 | 19.0 | 0.26 / 2.47 / 7.6 | 0.16 / 2.06 / 7.6 | 0.46 / 3.87 / 212.9 | 1 |
| 2 | 19.0 | 0.34 / 5.11 / 215.1 | 0.20 / 1.39 / 43.6 | 0.59 / 6.87 / 215.8 | 6 |
| 3 | 19.0 before, 30.6 after: **excluded** | 0.34 / 24.0 / 80.5 | 0.19 / 14.8 / 123.8 | 0.58 / 34.6 / 124.1 | 26 |
| 4 | **30.6, over the fence, excluded** | 0.26 / 2.25 / 198.5 | 0.16 / 0.30 / 0.5 | 0.44 / 2.46 / 199.1 | 2 |
| 5 | **30.6, over the fence, excluded** | 0.27 / 2.57 / 173.5 | 0.17 / 0.32 / 92.5 | 0.47 / 2.84 / 174.1 | 2 |
| 6 | 18.1 | 0.33 / 4.43 / 156.1 | 0.18 / 0.65 / 24.0 | 0.55 / 4.86 / 156.6 | 4 |
| 7 | 18.1 | 0.39 / 2.80 / 13.0 | 0.23 / 1.01 / 7.1 | 0.67 / 3.84 / 13.3 | 0 |
| 8 | 18.1 | 0.32 / 2.38 / 8.5 | 0.20 / 0.40 / 7.9 | 0.56 / 2.62 / 15.0 | 0 |
| 9 | 17.8 | 0.29 / 3.07 / 195.0 | 0.17 / 0.44 / 2.5 | 0.50 / 3.40 / 195.5 | 2 |
| 10 | 17.8 | 0.31 / 4.39 / 155.0 | 0.18 / 0.35 / 101.8 | 0.53 / 4.61 / 160.7 | 2 |

The sampler reads the load before and after each run. It jumped from 19.0 to 30.6 during run 3, and runs 4 and 5 started above the fence's 24, so runs 3–5 are excluded and the gated runs 6–10 were added. Run 3's p99 is 5–10 times any other run's; runs 4 and 5 look like the kept runs.

Over the 7 kept runs (1, 2, 6–10), whole replace: **p50 0.46–0.67 ms (median 0.55), p99 2.6–6.9 ms (median 3.9), max 13–216 ms**. 15 of 7,000 replaces (0.21%) took over 20 ms, and 5 of 7 runs had at least one.

Controls:
- `pg_test_fsync`, one 8 kB write: `fsync` 106 µs/op, `fdatasync` 82 µs/op.
- tmpfs: whole replace p50 0.006 ms, max 0.04 ms, 0 over 20 ms in 3,000 replaces. So the stalls are in the virtual disk path, not in vCPU scheduling.

## Reading

- A guest fsync costs 0.1–0.3 ms at p50. That is far below the Mac's own `F_FULLFSYNC` (about 5 ms, E4-mac). So the vz disk almost certainly does not force a full device flush per guest flush (inferred from the gap; the vz caching mode was not inspected). This number is a floor, not OVH's cost. On OVH, `fsync` on NVMe goes through the drive's flush, whose cost depends on whether the drive has power-loss protection (unknown here).
- The 100–216 ms stalls, about 0.2% of replaces, come from the disk path (the tmpfs control rules out scheduling). Their likely source is the host flushing the image file while a heavy eve workload runs on the same Mac (guess).
- C3's two fsyncs per `get` cost about 1 ms at p50 and 4–7 ms at p99 here: inside 20 ms, except for the rare stall.

## Verdict

Hypothesis ("one atomic file per lease fits a 20 ms `get` budget on Linux"): **INCONCLUSIVE for OVH.** Within this VM it fits at p50 and p99, with 0.2% stalls over 20 ms. But the VM disk does not flush like a real device, so it cannot stand in for OVH. Selects nothing on its own; E4-mac, a real disk, already makes the case for the journal (fork 4). To settle Linux, rerun `linux-tools/e4/main.go` on OVH; it is a single static binary.

Cleanup: `~/.lx/e4-linux` and `/dev/shm/e4-linux` removed, along with the VM.
