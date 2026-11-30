# Final cleanup (run only once lease is built, tested and working; Edo, 30 Nov 2026)

Edo asked for a full cleanup of the Mac's old container tooling, as the very last step of the lease work:

- [ ] Before removing anything, confirm nothing depends on Colima: `lease doctor --strays`, a grep of `~/dev` and `~/.claude/skills` for `colima`, `lima` and `docker context`, and eve's `--inspector-docker` given another engine (design §11, risk 8).
- [ ] Uninstall Colima and Lima (`colima delete --data` for every profile, `brew uninstall colima lima`, remove `~/.colima`), once no recipe or agent depends on them.
- [ ] Remove OrbStack's leftovers (`~/Library/Group Containers/HUAQ24HBR6.dev.orbstack`, if Edo has not already trashed it) and check for any other OrbStack trace.
- [ ] Remove the stale Docker context and socket references (`docker context ls`) that point at Colima.
- [ ] Remove experiment leftovers: `~/.lx`, and any `lease-exp-*` state.
- [ ] Decide whether the `docker` CLI stays (only if `socktainer` needs it).
- [ ] Prove the end state: no VM running, no leftover disks, `lease` on Apple `container` working.
