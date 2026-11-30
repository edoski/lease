# E6-mac. A database clone against a fresh build (measured, 30 Nov 2026 14:09:47–14:10:33)

Machine: Edo's Mac, macOS 27.0, APFS internal SSD, 12 cores, 96 GB. Load during the runs: 13.6 to 18.7; it reached 23.25 by the last line. Memory free 83 to 87%.

**Version:** PostgreSQL **17.11** (Homebrew) with pgvector **0.8.7**. CI uses PG16 with pgvector (`pgvector/pgvector:pg16`), but Homebrew's pgvector is built only for PG17 and PG18, so PG17 it is. It matches the sandbox and OVH.

## Commands (`mac-tools/e6.py`)

- **Cluster:** `initdb -U postgres --auth=trust` under `~/.lx/e6-mac/data`, started on a free loopback port with fsync on (the default).
- **(a) Fresh build**, the way CI and the sandbox build an empty database (`postgres.ts` `pushSchema`):
  1. `CREATE DATABASE fresh_i`;
  2. `CREATE EXTENSION vector`;
  3. `drizzle-kit push --force` from `packages/database` with `POSTGRES_URL`;
  4. `psql -1 -f` for each of `HAND_MIGRATIONS` (0053, 0057, 0084, 0089).
  It ran 5 times. Each result had 118 tables.
- **Template:** `tpl`, built the same way. It is 12 MB.
- **(b1)** `CREATE DATABASE clone_i TEMPLATE tpl STRATEGY WAL_LOG` (the default) 5 times, then `FILE_COPY` 5 times. Every clone had 118 tables.
- **(b2)** Stop the cluster (0.11 s), then `cp -c -R data cloneN`. APFS `clonefile` works. The cluster was 321 MB at that point and held the 16 databases above. Then start the clone and wait until it is ready. It ran 5 times, and each clone's `tpl` had 118 tables. One plain `cp -R` was timed for comparison.

## Results (measured)

| Way | n | Median | Min | Max |
|---|---|---|---|---|
| (a) fresh build (whole) | 5 | **1.90 s** | 1.69 s | 2.20 s |
| … of which `drizzle-kit push` | 5 | 1.58 s | 1.40 s | 1.82 s |
| … of which the 4 hand migrations | 5 | 0.18 s | 0.15 s | 0.25 s |
| (b1) `CREATE DATABASE … TEMPLATE` `WAL_LOG` | 5 | **0.151 s** | 0.134 s | 0.199 s |
| (b1) `… TEMPLATE` `FILE_COPY` | 5 | 0.157 s | 0.135 s | 1.106 s (first run; its checkpoint) |
| (b2) `cp -c -R` of the stopped cluster (321 MB) | 5 | 2.20 s | 2.06 s | 3.68 s |
| (b2) `cp -c` plus start until ready | 5 | 2.36 s | 2.19 s | 3.84 s |
| plain `cp -R` of the same cluster | 1 | 8.97 s | | |

## Reading

- A template clone is about **12× faster** than a fresh build: 0.15 s against 1.9 s.
- Both are cheap on this schema-only database. A clone saves about 1.75 s per lease. The larger win is for a *seeded* template, where the seed cache restore is documented at about 12 s and a full seed at 35 to 45 s (inferred; not timed here).
- `cp -c` of a whole cluster is **slower** than both, at 2.2 s. `clonefile` is per file and a cluster has thousands, and it needs the source stopped. It only pays when a lease needs a whole cluster, as the sandbox's own cluster does. The plain-copy comparison shows `clonefile` still beats a real copy about 4×.

## Verdict

"A template clone gives each lease eve's migrated test database in under a second": **VERIFIED** on the Mac. Median 0.151 s, worst 0.199 s with `WAL_LOG`.

## Selects

Fork 12: **a shared, content-keyed template, cloned with `CREATE DATABASE … TEMPLATE`** (default `WAL_LOG`). E6-linux reached the same verdict on ext4. Use `cp -c` of a cluster only for whole-cluster leases. It is not the fast path for a database lease.

Cleanup: the script stopped every cluster it started with `pg_ctl stop -m fast` and deleted each clone. No process names `~/.lx/e6-mac`, there is no `postmaster.pid`, and `~/.lx/e6-mac` is deleted. Raw log: `mac-tools/logs/e6/e6.log`.
