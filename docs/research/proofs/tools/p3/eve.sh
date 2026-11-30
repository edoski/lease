#!/bin/bash
# eve.sh <root> <args...> : eve's sandbox CLI with HOME, XDG_STATE_HOME and TMPDIR inside <root>
root=$1; shift
mkdir -p "$root/h" "$root/s" "$root/t"
cd /Users/edo/.t3/worktrees/amoreg-eve/t3-11cb0ded-262edb4c1445f644/apps/server
exec env HOME="$root/h" XDG_STATE_HOME="$root/s" TMPDIR="$root/t/" BUN_INSTALL_CACHE_DIR=/Users/edo/.bun/install/cache node scripts/sandbox/cli.ts "$@"
