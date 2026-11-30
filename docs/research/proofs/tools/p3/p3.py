import json, os, subprocess, sys, time, signal, urllib.request
ROOT = sys.argv[1]          # ~/.lx/p4/1
R = sys.argv[2]             # sandbox root
SVCS = sys.argv[3].split(',')
EVE = os.path.expanduser('~/.lx/tools/eve.sh')
UP = ['up','--pg','--api','--findings-next','--seed','--instance','61']
def state(): return json.load(open(f'{R}/state.json'))
def pids(st): return {s['name']: s['pid'] for s in st['services']}
def psql(sql, port):
    env = dict(os.environ, PGPASSWORD=open(f'{R}/postgres/password').read().strip())
    r = subprocess.run(['psql','-h','127.0.0.1','-p',str(port),'-U','sandbox','-d','amoreg_sandbox_state','-Atc',sql],capture_output=True,text=True,env=env)
    return r.stdout.strip() or ('ERR '+r.stderr.strip()[:80])
def me(port, cookie_name, token):
    req = urllib.request.Request(f'http://127.0.0.1:{port}/api/amoreg/auth/me', headers={'cookie': f'{cookie_name}={token}'})
    try: return urllib.request.urlopen(req, timeout=5).status
    except urllib.error.HTTPError as e: return e.code
    except Exception as e: return 'ERR '+type(e).__name__
def cookie_name(port):
    try: return json.load(urllib.request.urlopen(f'http://127.0.0.1:{port}/api/auth/session', timeout=5))['auth']['sessionCookieName']
    except Exception as e: return None
def snap(st, tokens):
    p = st['ports']; pg = p['postgres']; srv = p['server']
    cn = cookie_name(srv)
    return {
      'pids': pids(st),
      'threads': psql('select count(*) from amoreg_orch_v2.orchestration_v2_projection_threads', pg),
      'chat_threads': psql('select count(*) from amoreg_state.amoreg_chat_threads', pg),
      'auth_sessions': psql('select count(*) from amoreg_orch_v2.auth_sessions', pg),
      'signins': {k: me(srv, cn, v['token']) for k, v in tokens.items()},
      'signing_key_inode': os.stat(f'{R}/home/userdata/secrets/server-signing-key.bin').st_ino if os.path.exists(f'{R}/home/userdata/secrets/server-signing-key.bin') else None,
      'home_inode': os.stat(f'{R}/home').st_ino if os.path.exists(f'{R}/home') else None,
    }
for i, svc in enumerate(SVCS, 1):
    gate = subprocess.run([os.path.expanduser('~/.lx/tools/loadgate.sh')],capture_output=True,text=True).stdout.strip()
    st = state()
    tokens = json.load(open(f'{R}/home/sandbox-sign-ins.json'))
    before = snap(st, tokens)
    victim = before['pids'][svc]
    pgid = os.getpgid(victim)
    assert pgid == victim, (svc, victim, pgid)
    os.killpg(pgid, signal.SIGKILL)   # the recorded service's own group: the service and its children
    time.sleep(1)
    t = time.time()
    r = subprocess.run([EVE, ROOT] + UP, capture_output=True, text=True)
    wall = round(time.time() - t, 1)
    st2 = state()
    after = snap(st2, tokens)
    others = [n for n in before['pids'] if n != svc]
    changed = [n for n in others if after['pids'].get(n) != before['pids'][n]]
    stat = subprocess.run([EVE, ROOT, 'status', '--json', '--instance', '61'], capture_output=True, text=True)
    try:
        sj = json.loads(stat.stdout); healthy = sj.get('services') and all(s.get('healthy', True) for s in sj['services'])
    except Exception: healthy = 'unparsed'
    modes = [l for l in r.stderr.splitlines() if any(k in l for k in ('starting clean','resuming','already up','starting ','stopping the previous'))][:4]
    print(json.dumps({'cycle': i, 'killed': svc, 'victim_pid': victim, 'rc': r.returncode, 'up_s': wall, gate.split('=')[0]: gate.split('=')[-1],
        'back': after['pids'].get(svc) not in (None, victim), 'other_pids_changed': f'{len(changed)}/{len(others)}',
        'threads': [before['threads'], after['threads']], 'chat_threads': [before['chat_threads'], after['chat_threads']],
        'auth_sessions': [before['auth_sessions'], after['auth_sessions']], 'old_signins_after': after['signins'], 'signins_before': before['signins'],
        'home_inode_same': before['home_inode'] == after['home_inode'], 'signing_key_same': before['signing_key_inode'] == after['signing_key_inode'],
        'status_healthy': healthy, 'up_said': modes}), flush=True)
    open(f'{os.path.dirname(__file__)}/cycle{i}.err','w').write(r.stderr)
