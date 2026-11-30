#!/bin/bash
# Emulates a T3 restart on Linux, per T3's shipped code: the agent's t3code-*.scope stopped at session end,
# the whole app-t3code-agents-*.slice stopped at server start (stopLeftoverAgents), t3code.service (KillMode=mixed) restarted.
B=~/.lx/p5/bin/leased; S=~/.lx/p5/d.sock
mkdir -p ~/.config/systemd/user
printf '[Service]\nExecStart=/bin/sleep 1000000\nKillMode=mixed\n' > ~/.config/systemd/user/t3sim.service
systemctl --user daemon-reload; systemctl --user start t3sim.service
systemd-run --user --scope --quiet --slice=app-t3code-agents-sim.slice --unit=t3code-claude-sim -- bash -c "$B call $S '{\"op\":\"get\",\"name\":\"L1\"}' > /tmp/get.json; sleep 1000000" &
for i in $(seq 1 50); do [ -s /tmp/get.json ] && break; sleep 0.1; done
CHILD=$(python3 -c 'import json;print(json.load(open("/tmp/get.json"))["pid"])'); DAEMON=$(python3 -c 'import json;print(json.load(open("/tmp/get.json"))["daemon"])')
echo "child=$CHILD cgroup=$(cut -d: -f3 /proc/$CHILD/cgroup) daemon=$DAEMON cgroup=$(cut -d: -f3 /proc/$DAEMON/cgroup)"
systemctl --user stop t3code-claude-sim.scope; systemctl --user stop app-t3code-agents-sim.slice; systemctl --user restart t3sim.service; sleep 1
echo "after T3 restart: agent scope=$(systemctl --user is-active t3code-claude-sim.scope) child_alive=$(kill -0 $CHILD 2>/dev/null && echo yes || echo no) daemon_alive=$(kill -0 $DAEMON 2>/dev/null && echo yes || echo no)"
echo "get after restart: $($B call $S '{"op":"get","name":"L1"}')"
kill -9 $DAEMON; sleep 0.5
echo "after daemon SIGKILL: service=$(systemctl --user is-active lease-proof.service) socket=$(systemctl --user is-active lease-proof.socket) child_alive=$(kill -0 $CHILD 2>/dev/null && echo yes || echo no)"
echo "get after daemon kill: $($B call $S '{"op":"get","name":"L1"}')"
echo "rm: $($B call $S '{"op":"rm","name":"L1"}')"; sleep 1.5
echo "after rm: child_alive=$(kill -0 $CHILD 2>/dev/null && echo yes || echo no) service=$(systemctl --user is-active lease-proof.service) lease_units=$(systemctl --user list-units --no-legend 'lease-L1*' | wc -l) leased_procs=$(pgrep -fc 'leased daemon')"
systemctl --user stop t3sim.service; rm -f ~/.config/systemd/user/t3sim.service /tmp/get.json; systemctl --user daemon-reload
