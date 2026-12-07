#!/bin/bash
# placecheck: placement end to end, from this Mac to a real peer, through test installs of this checkout's lease on
# both (their own root, activation and config), so neither machine's own lease is touched (docs/placement.md).
#
#   lease run -- scripts/place/placecheck.sh [peer]      (default: the first of this machine's [place] peers; --keep leaves the test installs)
#
# Legs: a placed run end to end (commit, uncommitted diff, untracked file, input outside git, prepare, stream, exit
# code, fetched artefact), the decision lines, two runs of one checkout at once, a lease got inside a placed run, what
# ls shows on both machines while one runs, a gone checkout's folders pruned, and every way one end can die: the
# command must be gone from the peer, and no process of the run left on either machine.
set -uo pipefail
PEER=$(sed -n 's/^peers *= *\[ *"\([^"]*\)".*/\1/p' "${LEASE_ROOT:-$HOME/.lease}/config.toml" 2>/dev/null | head -1) KEEP=0
for a in "$@"; do case $a in --keep) KEEP=1 ;; *) PEER=$a ;; esac; done
[ -n "$PEER" ] || { echo "placecheck: no peer: name one, or list it in [place] peers of ~/.lease/config.toml"; exit 2; }
REPO=$(cd "$(dirname "$0")/../.." && pwd)
T=$HOME/.lx/place BIN=$HOME/.lx/place-bin TOKEN=plc$$
export LEASE_ROOT=$T LEASE_OWNER=test:place/$TOKEN
L=$BIN/lease
CO=$HOME/.lx/place-co CO2=$HOME/.lx/place-co2
pass=0 fail=0
ok() { echo "ok   $*"; pass=$((pass + 1)); }
bad() { echo "FAIL $*"; fail=$((fail + 1)); }
peer() { ssh -o BatchMode=yes "$PEER" "$@"; }
gone_within() { # <seconds> <pattern>: the peer runs nothing matching it within the time
  local end=$(($(date +%s) + $1))
  while [ "$(date +%s)" -lt $end ]; do peer "pgrep -f '$2' >/dev/null" || return 0; sleep 1; done
  return 1
}

echo "== installing test leases on this Mac and $PEER"
mkdir -p "$BIN"
(cd "$REPO" && go build -o "$BIN/lease" ./cmd/lease && GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o "$BIN/lease-linux" ./cmd/lease) || { echo "build failed"; exit 1; }
peer 'mkdir -p ~/.lx/place-bin' && scp -q "$BIN/lease-linux" "$PEER:.lx/place-bin/lease" || exit 1
peer 'printf "#!/bin/sh\nLEASE_ROOT=\"\$HOME/.lx/place\" exec \"\$HOME/.lx/place-bin/lease\" \"\$@\"\n" > ~/.lx/place-bin/lease-test && chmod +x ~/.lx/place-bin/lease-test'
"$L" setup --label dev.lease.test.place >/dev/null || exit 1
printf '\n[place]\npeers = ["%s"]\nlease = ".lx/place-bin/lease-test"\n' "$PEER" >> "$T/config.toml"
# a tool only runs placed there have, on [place] path: the placed command must find it as its own program
peer 'mkdir -p ~/.lx/place-tools && printf "#!/bin/sh\ncase \$1 in --version) echo \"placetool 1.2.3\";; *) echo \"placetool ran \$*\";; esac\n" > ~/.lx/place-tools/placetool && chmod +x ~/.lx/place-tools/placetool'
peer '~/.lx/place-bin/lease-test setup --label leaseplace >/dev/null && printf "\n[place]\npath = [\"%s\"]\n" "$HOME/.lx/place-tools" >> ~/.lx/place/config.toml'

teardown() {
  pkill -f "$TOKEN" 2>/dev/null
  peer "pkill -f '$TOKEN'" 2>/dev/null
  if [ $KEEP = 1 ]; then echo "kept $T, $CO and the test install on $PEER"; return; fi
  "$L" setup --uninstall --label dev.lease.test.place >/dev/null 2>&1
  peer '~/.lx/place-bin/lease-test setup --uninstall --label leaseplace >/dev/null 2>&1; systemctl --user stop leaseplace.slice 2>/dev/null; rm -rf ~/.lx/place ~/.lx/place-bin ~/.lx/place-tools'
  ssh -o ControlPath="/tmp/lease-cm-$(id -u)/%C" -O exit "$PEER" 2>/dev/null
  rm -rf "$T" "$BIN" "$CO" "$CO2"
}
trap teardown EXIT

echo "== a fixture checkout"
rm -rf "$CO" "$CO2" && mkdir -p "$CO" && cd "$CO" && git init -q && git config user.email p@x && git config user.name p
cat > lease.toml <<EOF
lease = 1

[place.job]
match = "sh job.sh"
tools = { git = "2." }
prepare = "echo prepared > .prepared"
with = ["inputs"]
fetch = ["out"]

[place.tool]
match = "placetool"
tools = { placetool = "1.2" }

[place.missing]
match = "sh missing.sh"
with = ["not-there"]

[recipe.box]
summary = "a process the placed job leases"

[[recipe.box.step]]
proc = "box"
run = ["sleep", "3000"]
EOF
cat > job.sh <<'EOF'
case $1 in
  sleep) exec bash -c 'while :; do sleep 1; done' "$2" ;;
  slow) sleep 8; pwd; exit 0 ;;
  lease) "$HOME/.lx/place-bin/lease" get box >/dev/null && echo "leased"; exit 0 ;;
  pwd) echo "host=$(hostname) pwd=$(pwd)"; exit 0 ;;
esac
echo "host=$(hostname)"; cat .prepared; git status --short | tr '\n' ' '; echo; cat inputs/data.txt; cat dirty.txt
mkdir -p out && hostname > out/result.txt
echo to-stderr >&2
exit "$1"
EOF
printf 'inputs/\nout/\n.prepared\n' > .gitignore
mkdir -p sub && echo "echo missing-ran-here" > missing.sh && echo keep > sub/.keep
echo base > dirty.txt
git add -A && git commit -qm fixture
echo changed >> dirty.txt && echo new > untracked.txt && mkdir -p inputs && echo "input-outside-git" > inputs/data.txt

echo "== legs"
out=$("$L" run --place "$PEER" -- sh job.sh 7 2>"$T/err1"); code=$?
err=$(cat "$T/err1")
ph=$(peer hostname)
[ $code = 7 ] && ok "exit code passes through (7)" || bad "exit code $code"
echo "$out" | grep -q "host=$ph" && ok "ran on $PEER" || bad "not on $PEER: $out"
echo "$out" | grep -q prepared && ok "prepare ran first" || bad "no prepare: $out"
echo "$out" | grep -q 'M dirty.txt' && echo "$out" | grep -q '?? untracked.txt' && echo "$out" | grep -q '^changed' && ok "uncommitted diff and untracked file arrived" || bad "dirty state: $out"
echo "$out" | grep -q input-outside-git && ok "input outside git arrived" || bad "input: $out"
echo "$err" | grep -q to-stderr && ok "stderr streams" || bad "stderr: $err"
[ "$(cat out/result.txt 2>/dev/null)" = "$ph" ] && ok "artefact fetched" || bad "artefact: $(cat out/result.txt 2>&1)"
echo "$err" | grep -q "^lease: place: $PEER: asked for" && echo "$err" | grep -q "^lease: place: ran on $PEER exit=7" && ok "decision and end lines" || bad "lines: $err"

out=$(cd sub && "$L" run --place "$PEER" -- sh ../job.sh pwd 2>/dev/null)
echo "$out" | grep -q "host=$ph pwd=.*/w-[^/]*/sub\$" && ok "a run from a subfolder runs in the same folder there" || bad "subfolder: $out"
out=$("$L" run --place "$PEER" -- placetool hello 2>&1)
echo "$out" | grep -q "placetool ran hello" && ok "the command's own program is found on the peer's [place] path" || bad "tool: $out"
out=$("$L" run --place "$PEER" -- sh missing.sh 2>&1)
echo "$out" | grep -q "running it here" && echo "$out" | grep -q missing-ran-here && ok "a sync that fails runs the command here" || bad "fallback: $out"

err=$("$L" run -- sh job.sh 0 2>&1 >/dev/null)
echo "$err" | grep -q '^lease: place: ' && ok "a declared run decides: $(echo "$err" | grep '^lease: place: ' | head -1 | cut -c1-120)" || bad "no decision: $err"
err=$("$L" run -- sh -c true 2>&1)
echo "$err" | grep -q '^lease: place' && bad "an undeclared run decided: $err" || ok "an undeclared run runs here, silently"
err=$("$L" run --quiet -- sh job.sh 0 2>&1 >/dev/null)
echo "$err" | grep -q 'stays: a timing run' && ok "a timing run stays" || bad "quiet: $err"
err=$("$L" run --place here -- sh job.sh 0 2>&1 >/dev/null)
echo "$err" | grep -q 'stays: --place here' && ok "--place here stays" || bad "here: $err"

"$L" run --place "$PEER" -- sh job.sh slow >"$T/a" 2>&1 & a=$!
sleep 1
"$L" run --place "$PEER" -- sh job.sh slow >"$T/b" 2>&1 & b=$!
sleep 4
ls_mac=$("$L" ls --all); ls_peer=$(peer '~/.lx/place-bin/lease-test ls --all')
wait $a; ca=$?; wait $b; cb=$?
wa=$(grep -o '/w-[^ ]*' "$T/a" | head -1); wb=$(grep -o '/w-[^ ]*' "$T/b" | head -1)
[ $ca = 0 ] && [ $cb = 0 ] && [ -n "$wa" ] && [ "$wa" != "$wb" ] && ok "two runs of one checkout at once take two work folders ($wa, $wb)" || bad "concurrent: $ca $cb '$wa' '$wb'"
echo "$ls_mac" | grep -q "^placed: pid .* on $PEER" && echo "$ls_mac" | grep -q "^peer $PEER: load" && ok "ls --all here shows the placed run and the peer" || bad "ls here: $ls_mac"
echo "$ls_peer" | grep -q "^placed here: pid .* from $(hostname -s)" && ok "ls --all on $PEER shows the run placed there" || bad "ls there: $ls_peer"

out=$("$L" run --place "$PEER" -- sh job.sh lease 2>&1)
echo "$out" | grep -q leased || bad "the placed job's get: $out"
end=$(($(date +%s) + 60)); left=1
while [ "$(date +%s)" -lt $end ]; do peer '~/.lx/place-bin/lease-test ls --all' | grep -q '^box-' || { left=0; break; }; sleep 2; done
[ $left = 0 ] && ok "a lease got inside a placed run goes when the run ends" || bad "the box lease outlived its run: $(peer '~/.lx/place-bin/lease-test ls --all' | grep '^box')"

for way in kill-cli kill-ssh int-cli freeze-link kill-peer-end; do
  m="$TOKEN-$way"
  "$L" run --place "$PEER" -- sh job.sh sleep "$m" >"$T/$way" 2>&1 & cli=$!
  for _ in $(seq 1 60); do peer "pgrep -f '[d]one $m' >/dev/null" && break; sleep 1; done
  limit=5
  case $way in
    kill-cli) kill -9 $cli ;;
    kill-ssh) kill -9 "$(pgrep -P $cli -f 'run --placed')" ;;
    int-cli) kill -INT $cli ;;
    freeze-link) master=$(pgrep -f "lease-cm-$(id -u)/.*\[mux\]" | head -1); kill -STOP "$master"; limit=40 ;;
    kill-peer-end) peer "pkill -9 -f '[r]un --placed .* sh job.sh sleep $m'" ;;
  esac
  t0=$(date +%s)
  if gone_within $limit "[d]one $m"; then ok "$way: the command left $PEER in $(($(date +%s) - t0))s"; else bad "$way: still on $PEER after ${limit}s"; fi
  [ "$way" = freeze-link ] && kill -CONT "$master"
  sleep 1; kill -9 $cli 2>/dev/null; wait $cli 2>/dev/null
done
sleep 2
left=$(peer "pgrep -fa '$TOKEN' | grep -v pgrep" ; pgrep -fa "$TOKEN" | grep -v -e pgrep -e placecheck)
[ -z "$left" ] && ok "no process of the runs left on either machine" || bad "left: $left"

git clone -q "$CO" "$CO2" && (cd "$CO2" && mkdir -p inputs && echo x > inputs/data.txt && "$L" run --place "$PEER" -- sh job.sh 0 >/dev/null 2>&1)
n2=$(peer "grep -l '$CO2\$' .lx/place/placement/*/w-*.origin 2>/dev/null | wc -l")
rm -rf "$CO2"
"$L" run --place "$PEER" -- sh job.sh 0 >/dev/null 2>&1
n3=$(peer "grep -l '$CO2\$' .lx/place/placement/*/w-*.origin 2>/dev/null | wc -l")
[ "$n2" -ge 1 ] && [ "$n3" = 0 ] && ok "a gone checkout's work folders are pruned" || bad "prune: before $n2, after $n3"

echo "placecheck: $pass passed, $fail failed"
[ $fail = 0 ]
