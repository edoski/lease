# E6-linux. eve's test database: fresh build vs template clone, on ext4 (measured, 30 Nov 2026 13:59–14:01)

Machine: Lima VM `lease-exp-linux` (vz, 4 vCPU, 5 GiB) on Edo's Mac. Ubuntu 26.04.1, ext4 on a VM disk (see E4-linux for what that disk does on flush). **PostgreSQL 17.12 (PGDG apt, `17.12-1.pgdg26.04+1`) with pgvector 0.8.7 (`postgresql-17-pgvector` from PGDG)**, as on OVH. A private cluster under `~/.lx/e6-linux/pg` with initdb defaults (fsync on, `shared_buffers` 128 MB), on a unix socket plus 127.0.0.2. Node 22.23.5.
Load: Mac 1-minute load 12.8 to 15.7, memory free 86%. VM load 0.18 to 0.23. Every round waited for Mac load under 24 (`linux-tools/gate.sh`; logs in `linux-tools/out/e6-*.txt`).

## Which schema

eve's real one, `origin/dev` at `ced317e0`, exported with `git archive` (`packages/database`, `packages/platform-shared`) and mounted read-only. The checkout was not touched.

- **eve's migration journal does not replay from an empty database (measured).** Entry 0021 runs `ALTER TABLE "QuizSubmission" ADD COLUMN "metadata"`, but no migration file creates that table; only the Drizzle schema (`src/schema/quiz.ts`) defines it. The error is `relation "QuizSubmission" does not exist`. Replaying all 98 `.sql` files in filename order fails earlier, on the dev seed in `0013_add_global_admin_dev.sql` (`GlobalAdmin_userId_User_id_fk`). So `db:migrate` cannot build a fresh test database.
- So "fresh" here means CI's recipe for disposable databases (`.github/workflows/ci.yml`, "Initialize disposable governance database"): `CREATE EXTENSION IF NOT EXISTS vector`, then `drizzle-kit push --force`, with `drizzle-kit@0.31.10 drizzle-orm@0.45.2 postgres@3.4.4` as CI pins them. `@repo/shared` is linked to the exported `platform-shared`.
- Result: 118 tables, 245 indexes, 221 foreign keys, `vector` installed. The database is 13 MB, of which an empty database is 7.6 MB.

## Commands

`linux-tools/e6.py setup` builds `eve_tpl` by push and dumps its schema. Then `linux-tools/e6.py round N` runs for N = 1 to 5, the four ways interleaved, in reversed order on even rounds:

- **fresh-push**: `createdb` + `CREATE EXTENSION vector` + `drizzle-kit push --force` (CI's way).
- **fresh-sql**: `createdb` + `psql -1 -f schema.sql` (the `pg_dump --schema-only` of `eve_tpl`). This is the fastest a fresh build can be: no Node, no introspection.
- **clone-wal**: `CREATE DATABASE … TEMPLATE eve_tpl STRATEGY WAL_LOG` (the default since PG 15).
- **clone-file**: the same with `STRATEGY FILE_COPY`, which checkpoints twice.

Each result is checked against the template's table, index, foreign-key and extension counts, then dropped; the drop is timed apart. Times are wall clock around the client command and include about 13 ms of `psql` start and connect (`select 1` measured 12.5–14.3 ms).

## Results (measured, ms, 5 runs each)

| Way | Runs | Median | Range | Counts match |
|---|---|---|---|---|
| fresh-push (CI) | 765, 698, 733, 742, 811 | **742** | 698–811 | 5/5 |
| fresh-sql (floor) | 180, 181, 170, 192, 204 | **181** | 170–204 | 5/5 |
| clone-wal | 38.0, 38.0, 38.5, 39.3, 40.4 | **38.5** | 38.0–40.4 | 5/5 |
| clone-file | 70.8, 65.7, 64.7, 64.6, 74.8 | **65.7** | 64.6–74.8 | 5/5 |
| drop (any) | | 21 | 20–31 | |

The ranges do not overlap. A clone is **19× faster than CI's push** and **4.7× faster than the fastest possible fresh build**. Taking out the `psql` start, a clone costs about 25 ms of server time.

## Reading

- What limits each way:
  - push is mostly Node startup, loading the TypeScript schema and introspection. The pure DDL takes about 170 ms of push's 740 ms.
  - The clones copy 13 MB of files. `WAL_LOG` beats `FILE_COPY` here because `FILE_COPY` forces checkpoints. For a much larger template, `FILE_COPY` would likely catch up (inferred, not measured).
- ext4 has no reflink, and it doesn't matter at this size: a plain block copy of the template clones in 38 ms.
- Does it matter? Even a fresh build stays under a second at eve's current schema. A clone saves about 0.7 s per database against CI's way. That is trivial next to an eve sandbox `up` (tens of seconds). It adds up only when a run makes many databases, such as one per test file.

## Verdict

Hypothesis (judge fork 12, "a template clone gets every lease its database in under a second"): **VERIFIED**. A clone takes 38 ms median, max 40 ms. A fresh build also fits the second (0.70–0.81 s with CI's push), but with little to spare, and it grows with the schema. Fork 12 selects **a shared template that leases clone with `CREATE DATABASE … TEMPLATE` (default `WAL_LOG`)**. It needs no filesystem reflink on OVH's ext4. The template must be built with `drizzle-kit push`, not by replaying eve's journal, because the journal does not replay from empty.

Cleanup: the cluster was stopped; `~/.lx/e6-linux` in the VM (cluster, Node, npm workspace) went with the VM. On the Mac, `~/.lx/e6-linux/eve-export` was removed.
