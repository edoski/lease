# P2: which SysV objects a killed PG 17 leaves, how they tie to the cluster; then fast shutdown (INT) with clients, timed.
import os, subprocess, sys, time, json, signal, re
BIN = sys.argv[1]; BASE = os.path.expanduser(sys.argv[2]); PORT = int(sys.argv[3]); RUNS = int(sys.argv[4])
D = f'{BASE}/d'; S = f'{BASE}/s'
def sh(*a, **k): return subprocess.run(a, capture_output=True, text=True, **k)
def ipcs():
    out = sh('ipcs', '-m', '-s').stdout
    objs = set()
    if sys.platform == 'darwin':
        for l in out.splitlines():
            p = l.split()
            if len(p) > 3 and p[0] in ('m', 's'): objs.add((p[0], p[1], p[2]))
    else:
        kind = None
        for l in out.splitlines():
            if 'Shared Memory' in l: kind = 'm'
            elif 'Semaphore' in l: kind = 's'
            p = l.split()
            if kind and len(p) > 2 and p[0].startswith('0x'): objs.add((kind, p[1], p[0]))
    return objs
def pidfile(): return open(f'{D}/postmaster.pid').read().splitlines()
def alive(pid):
    try: os.kill(pid, 0); return True
    except ProcessLookupError: return False
def start():
    r = sh(f'{BIN}/pg_ctl', '-D', D, '-o', f'-p {PORT} -k {S} -c listen_addresses=', '-l', f'{BASE}/log', '-w', 'start')
    assert r.returncode == 0, r.stderr
    return int(pidfile()[0])
def children(pid): return [int(x) for x in sh('pgrep', '-P', str(pid)).stdout.split()]
def psql(sql, db='postgres'): return sh(f'{BIN}/psql', '-h', S, '-p', str(PORT), '-d', db, '-Atc', sql)
os.makedirs(S, exist_ok=True)
if not os.path.exists(D): assert sh(f'{BIN}/initdb', '-D', D, '-A', 'trust', '-U', 'postgres').returncode == 0
os.environ['PGUSER'] = 'postgres'
ino = os.stat(D).st_ino
report = {'version': sh(f'{BIN}/postgres', '--version').stdout.strip(), 'datadir_inode': ino, 'datadir_inode_hex': hex(ino)}
# --- kill experiment
pre = ipcs()
pm = start()
pf = pidfile(); report['postmaster.pid'] = pf
post = ipcs(); mine = sorted(post - pre)
report['created_by_start'] = mine
kids = children(pm)
os.kill(pm, signal.SIGKILL)
t = time.time()
while any(alive(k) for k in kids) and time.time() - t < 30: time.sleep(0.05)
report['children_exit_after_kill_s'] = round(time.time() - t, 2)
after = ipcs(); left = sorted(after & set(mine))
report['left_after_SIGKILL'] = left
nattch = sh('ipcs', '-m', '-o').stdout if sys.platform == 'darwin' else sh('ipcs', '-m').stdout
report['left_detail'] = [l for l in nattch.splitlines() if any(o[1] in l.split() for o in left if o[0] == 'm')]
report['postmaster.pid_after_kill_exists'] = os.path.exists(f'{D}/postmaster.pid')
# --- restart of the same cluster: does it reclaim?
pm2 = start()
during = ipcs()
report['restart_reused_or_removed'] = {'old_still_present': sorted(set(left) & during), 'new': sorted(during - pre - set(left))}
r = sh(f'{BIN}/pg_ctl', '-D', D, '-m', 'fast', '-w', 'stop')
report['after_restart_and_fast_stop_left'] = sorted(ipcs() - pre)
# --- fast shutdown by INT with clients connected, timed
runs = []
for i in range(RUNS):
    pm = start()
    psql('create table if not exists big(id int, pad text)')
    psql("insert into big select g, repeat('x', 900) from generate_series(1, 150000) g")   # ~150 MB written, leaves dirty buffers
    clients = [subprocess.Popen([f'{BIN}/psql', '-h', S, '-p', str(PORT), '-d', 'postgres', '-c', 'select pg_sleep(600)'], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) for _ in range(10)]
    idle = [subprocess.Popen([f'{BIN}/psql', '-h', S, '-p', str(PORT), '-d', 'postgres'], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) for _ in range(10)]
    txn = subprocess.Popen([f'{BIN}/psql', '-h', S, '-p', str(PORT), '-d', 'postgres', '-c', "begin; insert into big select g, repeat('y', 900) from generate_series(1, 300000) g; select pg_sleep(600); commit"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    time.sleep(3)
    n = psql("select count(*) from pg_stat_activity where backend_type='client backend'").stdout.strip()
    dirty = psql("select count(*) from pg_buffercache where isdirty") if False else None
    load = os.getloadavg()[0]
    t = time.time(); os.kill(pm, signal.SIGINT)
    while alive(pm) and time.time() - t < 300: time.sleep(0.01)
    dt = round(time.time() - t, 3)
    for c in clients + idle + [txn]:
        try: c.kill()
        except Exception: pass
        c.wait()
    leftover = sorted(ipcs() - pre)
    runs.append({'run': i + 1, 'clients': n, 'load1': round(load, 1), 'INT_to_exit_s': dt, 'pid_gone': not alive(pm), 'ipc_left': leftover, 'pidfile_left': os.path.exists(f'{D}/postmaster.pid')})
    print(json.dumps(runs[-1]), flush=True)
report['fast_shutdown_runs'] = runs
json.dump(report, open(f'{BASE}/report.json', 'w'), indent=1)
print(json.dumps({k: v for k, v in report.items() if k != 'fast_shutdown_runs'}, indent=1))
