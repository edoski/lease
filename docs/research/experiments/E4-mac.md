# E4-mac. fsync cost on the Mac's APFS disk (measured, 30 Nov 2026 13:47–13:49)

Machine: Edo's Mac, 12 cores, 96 GB, internal SSD (APFS, Apple Fabric), Go 1.27.3 darwin/arm64.
Load during the runs: 1-minute load 12.6 to 14.6, memory free 87 to 88% (`uptime`, `memory_pressure` before each run; in `mac-tools/logs/e4.log`).

## Commands

- `mac-tools/fsyncbench/fsyncbench -dir ~/.lx/e4 -n 1000 -dirsync=false|true`: per iteration, open `lease.json.tmp`, write 1024 bytes, `os.File.Sync()` (Go issues `fcntl(F_FULLFSYNC)` on darwin), close, `rename` over `lease.json`; with `-dirsync` also `Sync()` the directory. "sync" times `Sync()` alone, "total" the whole replacement.
- `mac-tools/appendbench/appendbench -dir ~/.lx/e4/journal -n 1000`: append 200 bytes to one open journal, then `Sync()`.
- Three runs of 1000 each, alternating modes.

## Results (measured)

| Mode | Run | p50 | p90 | p99 | max | > 20 ms |
|---|---|---|---|---|---|---|
| atomic file, no dir sync (total) | 1 | 6.11 ms | 8.06 ms | 11.69 ms | 46.5 ms | 3 |
| | 2 | 5.21 ms | 7.34 ms | 12.68 ms | 105.7 ms | 3 |
| | 3 | 5.21 ms | 6.55 ms | 13.00 ms | 144.7 ms | 8 |
| atomic file + dir sync (total) | 1 | 11.13 ms | 14.15 ms | 17.57 ms | 52.0 ms | 6 |
| | 2 | 10.16 ms | 11.74 ms | 16.49 ms | 20.6 ms | 3 |
| | 3 | 10.64 ms | 12.74 ms | 16.85 ms | 23.0 ms | 2 |
| `Sync()` alone (F_FULLFSYNC) | 1–6 | 4.84–5.58 ms | 5.58–7.45 ms | 9.2–11.9 ms | 10.8–105 ms | |
| journal append + `Sync()` | 1 | 5.28 ms | 8.10 ms | 12.17 ms | 19.4 ms | |
| | 2 | 6.39 ms | 8.84 ms | 12.76 ms | 16.8 ms | |
| | 3 | 6.31 ms | 8.14 ms | 10.26 ms | 33.6 ms | |

Spread is clear: p50 varies 5.2–6.4 ms across all single-fsync modes, p99 10–13 ms; the occasional max of 46–145 ms (3–8 of 1000) is the tail.

## Reading

- One F_FULLFSYNC costs about **5 ms p50, 12 ms p99** on this disk, whether it is a rename-replaced file or a journal append. There is no cheap fsync on darwin.
- One atomic file per lease, written once per `get`: about 5–6 ms p50, 12–13 ms p99. Fits 20 ms at p99, but 0.3–0.8% of writes exceed 20 ms.
- C3's **two** fsyncs per `get` (or one file plus a directory sync): about 10–11 ms p50, **16.5–17.6 ms p99**. Inside 20 ms at p99 with only 2–3 ms to spare for everything else `get` does; 0.2–0.6% exceed 20 ms.
- A journal that fsyncs only before destructive effects puts **zero** fsyncs on a plain `get` that changes nothing destructive, and one (about 5 ms) where it does.

## Verdict

Hypothesis ("an atomic file per lease is affordable within 20 ms for `get`"): **VERIFIED for one fsync per `get`, INCONCLUSIVE-to-tight for two** (p99 16.5–17.6 ms leaves under 3.5 ms of the budget). Selects the **journal** (fork 4) for the hot path: fsync only before destructive effects, with C3's one plan file per lease written at create/shed, not on every `get`.

Cleanup: `~/.lx/e4` deleted (see the final list in RESULTS.md).
