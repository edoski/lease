# Final cleanup (run only once lease is built, tested and working; Edo, 30 Nov 2026)

Edo asked for a full cleanup of the Mac's old container tooling, as the very last step of the lease work. Done on 3 Dec 2026, after eve's change for it merged.

- [x] Before removing anything, confirm nothing depends on Colima: `lease doctor --strays` (only the `default` profile, which lease doesn't use), and a grep of `~/dev` and `~/.claude/skills` for `colima`, `limactl` and `docker context`. Live code no longer names it: eve's `dev` keeps one dated sentence in `local-sandbox.md`, and the check demo's `origin` dropped its use. Old builder checkouts and vendored code still mention it in comments. eve's `--inspector-docker` runs on Apple `container` (the same eve change).
- [x] Uninstall Colima and Lima: `colima delete default --data -f`, `brew uninstall colima lima`, and `~/.colima`, `~/.lima` and their caches removed.
- [x] Remove OrbStack's leftovers: the group container was already gone, and no other trace was found (app, `~/.orbstack`, shell profile, SSH config).
- [x] Remove the stale Docker context and socket references: `~/.docker` removed. No `/var/run/docker.sock` and no `DOCKER_HOST` in the shell profiles.
- [x] Remove experiment leftovers: `~/.lx` (empty) removed; no `lease-exp-*` state existed.
- [x] Decide whether the `docker` CLI stays: removed (`docker`, `docker-buildx`, `docker-compose`). On the Mac nothing needs it; `socktainer` was never adopted. eve's wrapper uses Apple `container` on macOS and the Docker CLI only on Linux.
- [x] Prove the end state: no VM process left after the proof, and no Colima disk. `lease get pg major=17` answered `PostgreSQL 17.11`, and `lease get container image=redis:7` ran on Apple `container` (`PONG`); both were removed with `lease rm`.
