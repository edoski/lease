# Emulates what a T3 restart does on macOS, per T3 0.1.10-nightly.20261113's shipped code:
#  - Claude runner stop: ps -A -o pid,ppid,pgid,lstart; descendants of the claude CLI by ppid (tracked across reparenting);
#    killClaudeDescendant: SIGKILL the group when the row leads one, else the pid.
#  - ACP terminatePosixOwnedProcessTree: same ppid ledger, SIGTERM x4, 1 s grace, SIGKILL x4.
#  - Electron stops the server child by signalling its process group (process.kill(-pid)).
import os, subprocess, sys, time, json, signal
B = os.path.expanduser('~/.lx/p5/bin/leased'); S = os.path.expanduser('~/.lx/p5/d.sock')
def table():
    rows = {}
    for l in subprocess.run(['ps', '-A', '-o', 'pid=,ppid=,pgid=,lstart='], capture_output=True, text=True).stdout.splitlines():
        p = l.split(None, 3); rows[int(p[0])] = (int(p[1]), int(p[2]), p[3])
    return rows
def descendants(rows, roots):
    found, todo = [], list(roots)
    while todo:
        r = todo.pop()
        for pid, (ppid, pgid, st) in rows.items():
            if ppid == r and pid not in found: found.append(pid); todo.append(pid)
    return found
def alive(pid):
    try: os.kill(pid, 0); return True
    except ProcessLookupError: return False
# a fake T3 server (own group, like pid 65298), a fake claude under it, and a tool shell (own group, like each Bash call) running the lease CLI
server = subprocess.Popen(['/bin/bash', '-c', 'sleep 100000 & wait'], start_new_session=True)
claude = subprocess.Popen(['/bin/bash', '-c', 'sleep 100000 & wait'])  # stands in for the claude CLI
tool = subprocess.run(['/bin/bash', '-c', f'set -m; {B} call {S} \'{{"op":"get","name":"L1"}}\''], capture_output=True, text=True)
got = json.loads(tool.stdout); child, daemon = got['pid'], got['daemon']
rows = table()
print(json.dumps({'lease_child': child, 'lease_child_ppid': rows[child][0], 'lease_child_pgid': rows[child][1], 'daemon': daemon, 'daemon_ppid': rows[daemon][0]}))
tracked = descendants(rows, [claude.pid, server.pid])
assert child not in tracked and daemon not in tracked, 'lease processes are inside the T3 tree'
# T3's kills
for pid in [claude.pid] + descendants(table(), [claude.pid]):
    r = table().get(pid)
    if r is None: continue
    try:
        if r[1] == pid: os.killpg(pid, signal.SIGKILL)
        else: os.kill(pid, signal.SIGKILL)
    except OSError: pass
for sig in [signal.SIGTERM] * 4 + [signal.SIGKILL] * 4:
    for pid in descendants(table(), [server.pid]) + [server.pid]:
        try: os.kill(pid, sig)
        except OSError: pass
try: os.killpg(server.pid, signal.SIGKILL)
except OSError: pass
claude.wait(); server.wait(); time.sleep(1.5)
print(json.dumps({'t3_tree_gone': not alive(claude.pid) and not alive(server.pid), 'lease_child_alive': alive(child), 'daemon_alive': alive(daemon)}))
# the next agent call after the restart
r = json.loads(subprocess.run([B, 'call', S, '{"op":"get","name":"L1"}'], capture_output=True, text=True).stdout)
print(json.dumps({'get_after_restart': r, 'same_child': r.get('pid') == child}))
# a daemon crash: SIGKILL by recorded pid; the child must stay, and the next activation adopts it
os.kill(daemon, signal.SIGKILL); time.sleep(0.5)
r = json.loads(subprocess.run([B, 'call', S, '{"op":"get","name":"L1"}'], capture_output=True, text=True).stdout)
print(json.dumps({'daemon_killed': not alive(daemon), 'lease_child_alive_after_daemon_kill': alive(child), 'get_after_daemon_kill': r, 'adopted_same_child': r.get('pid') == child}))
# release: the child stops, then the daemon exits on its own, leaving zero processes
r = json.loads(subprocess.run([B, 'call', S, '{"op":"rm","name":"L1"}'], capture_output=True, text=True).stdout)
new_daemon = r['daemon'] if 'daemon' in r else None
time.sleep(2.5)
left = [l for l in subprocess.run(['ps', '-Ao', 'pid=,command='], capture_output=True, text=True).stdout.splitlines() if 'leased daemon' in l or str(child) == l.split()[0]]
print(json.dumps({'rm': r, 'child_gone': not alive(child), 'lease_processes_left': left}))
