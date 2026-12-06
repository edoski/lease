#!/bin/bash
# For each way the Mac's end can die, start a placed `sleep`, kill that end, and time how long the
# command lives on OVH. Pass: gone, and no call of it left in OVH's lease.
# Usage: orphans.sh <the prototype's Mac build> <a checkout>   (docs/placement.md)
LEASE=$1
export LEASE_PLACE_PEERS=amoreg-ovh LEASE_PLACE_LEASE=.cache/lease/place/bin/lease
cd "$2"
alive() { ssh -o BatchMode=yes amoreg-ovh "pgrep -f '[s]leep $1' >/dev/null && echo yes || echo no"; }
for way in kill-cli kill-ssh int-cli stop-ssh remote-cli; do
  n=$((3000 + RANDOM % 900))
  $LEASE run --place amoreg-ovh -- sh -c "sleep $n; echo done" > /tmp/orph-$way.log 2>&1 &
  cli=$!
  for i in $(seq 1 40); do [ "$(alive $n)" = yes ] && break; sleep 1; done
  sshp=$(pgrep -P $cli -f 'placed' | head -1)
  echo "$way: running on OVH=$(alive $n) cli=$cli ssh=$sshp"
  case $way in
    kill-cli) kill -9 $cli ;;
    kill-ssh) kill -9 $sshp ;;
    int-cli) kill -INT $cli ;;
    remote-cli) ssh amoreg-ovh "pkill -9 -f '[l]ease run --placed -- sh -c sleep $n'" ;;
    stop-ssh) sshp=$(pgrep -f 'lease-cm-.*\[mux\]' | head -1); kill -STOP $sshp ;;   # a frozen link: the ssh master holds the connection and reads the heartbeat
  esac
  t0=$(date +%s)
  while [ "$(alive $n)" = yes ] && [ $(( $(date +%s) - t0 )) -lt 90 ]; do sleep 1; done
  echo "$way: gone on OVH after $(( $(date +%s) - t0 ))s (alive now: $(alive $n))"
  [ $way = stop-ssh ] && kill -CONT $sshp 2>/dev/null
  sleep 2; kill -9 $cli $sshp 2>/dev/null; wait $cli 2>/dev/null
  sed 's/^/    /' /tmp/orph-$way.log | grep -v '^    lease: place: synced' | tail -4
done
ssh amoreg-ovh 'echo "calls left on OVH:"; ~/.cache/lease/place/bin/lease state | python3 -c "import json,sys; d=json.load(sys.stdin); print(json.dumps(d.get(\"calls\"))[:600])"'
