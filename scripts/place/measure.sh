#!/bin/bash
# Measures the cost of moving a checkout (academy's, for the numbers in docs/placement.md) from the Mac to a peer, three ways.
# Usage: measure.sh <checkout> [peer]   (a throwaway clone: the script commits to it and dirties it; peer defaults to the first of this machine's [place] peers). docs/placement.md
set -euo pipefail
CO=$1
H=${2:-$(sed -n 's/^peers *= *\[ *"\([^"]*\)".*/\1/p' "${LEASE_ROOT:-$HOME/.lease}/config.toml" 2>/dev/null | head -1)}
[ -n "$H" ] || { echo "measure: no peer: name one, or list it in [place] peers of ~/.lease/config.toml"; exit 2; }
R='~/.cache/lease-place-measure'
t() { local s=$(perl -MTime::HiRes=time -e 'printf "%.3f", time'); "$@" >/dev/null 2>&1; local e=$(perl -MTime::HiRes=time -e 'printf "%.3f", time'); perl -e "printf '%.2f', $e-$s"; }
ssh $H "rm -rf $R && mkdir -p $R"
cd "$CO"
echo "checkout: $(git rev-parse --short HEAD), $(git ls-files | wc -l | tr -d ' ') files"

# A. a full bundle, every run
sz=$(git bundle create - HEAD 2>/dev/null | wc -c | tr -d ' ')
echo "A bundle-full: size=$((sz/1024/1024))MiB create+send=$(t sh -c "git bundle create - HEAD | ssh $H 'cat > $R/b.bundle'")s unpack=$(t ssh $H "git clone -q $R/b.bundle $R/a")s"

# B. a kept bare repo per checkout: git push sends only the missing objects
ssh $H "git init -q --bare $R/kept.git"
echo "B kept-clone cold push=$(t git push -q ssh://$H/home/edo/.cache/lease-place-measure/kept.git HEAD:refs/place/head)s"
ssh $H "git -C $R/kept.git worktree add -q --detach $R/work refs/place/head" >/dev/null 2>&1 || ssh $H "git clone -q $R/kept.git $R/work"
echo "   materialize-cold=$(t ssh $H "cd $R/work && git fetch -q origin refs/place/head && git checkout -qf FETCH_HEAD")s"
# a new commit, the usual case: a branch moved since the last run
echo "// measure $(date +%s)" >> studio/src/camera.ts && git commit -qam "measure: one more commit"
echo "   warm push (1 commit)=$(t git push -q ssh://$H/home/edo/.cache/lease-place-measure/kept.git HEAD:refs/place/head)s"
echo "   materialize-warm=$(t ssh $H "cd $R/work && git fetch -q origin refs/place/head && git checkout -qf FETCH_HEAD")s"

# The uncommitted part, for B: a binary diff against HEAD plus untracked files, as one tar on one ssh
echo "// dirty" >> studio/src/camera.ts; echo "x" > studio/untracked-measure.txt
dsz=$( (git diff HEAD --binary; git ls-files -z --others --exclude-standard | tar -cf - --null -T - ) | wc -c | tr -d ' ')
echo "   dirty: diff+untracked=${dsz}B apply=$(t sh -c "git diff HEAD --binary > /tmp/.d.$$; git ls-files -z --others --exclude-standard | tar -cf /tmp/.u.$$ --null -T -; cat /tmp/.d.$$ | ssh $H 'cd $R/work && git apply --whitespace=nowarn' && cat /tmp/.u.$$ | ssh $H 'cd $R/work && tar -xf -'; rm -f /tmp/.d.$$ /tmp/.u.$$")s"

# C. rsync of the worktree, git-ignored files left out
FILT=(--filter=':- .gitignore' --exclude=.git)
echo "C rsync cold=$(t rsync -a --delete "${FILT[@]}" ./ $H:.cache/lease-place-measure/rs/)s"
echo "   rsync warm, no change=$(t rsync -a --delete "${FILT[@]}" ./ $H:.cache/lease-place-measure/rs/)s"
echo "// again" >> studio/src/camera.ts
echo "   rsync warm, 1 file=$(t rsync -a --delete "${FILT[@]}" ./ $H:.cache/lease-place-measure/rs/)s"
