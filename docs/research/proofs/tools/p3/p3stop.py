import json, os, subprocess, sys, time, signal
sys.path.insert(0, os.path.dirname(__file__))
ROOT, R, SVCS = sys.argv[1], sys.argv[2], sys.argv[3].split(',')
EVE = os.path.expanduser('~/.lx/tools/eve.sh')
UP = ['up','--pg','--api','--findings-next','--seed','--instance','61']
import importlib.util
src = open(os.path.join(os.path.dirname(__file__),'p3.py')).read().split('for i, svc in enumerate')[0]
g = {'__file__': __file__}; sys.argv = ['x', ROOT, R, 'web']; exec(src, g)
for i, svc in enumerate(SVCS, 1):
    gate = subprocess.run([os.path.expanduser('~/.lx/tools/loadgate.sh')],capture_output=True,text=True).stdout.strip()
    st = g['state'](); tokens = json.load(open(f'{R}/home/sandbox-sign-ins.json'))
    before = g['snap'](st, tokens); victim = before['pids'][svc]
    assert os.getpgid(victim) == victim
    os.killpg(victim, signal.SIGKILL); time.sleep(1)
    t = time.time(); s = subprocess.run([EVE, ROOT, 'stop', '--instance', '61'], capture_output=True, text=True); ts = round(time.time()-t,1)
    t = time.time(); r = subprocess.run([EVE, ROOT] + UP, capture_output=True, text=True); tu = round(time.time()-t,1)
    after = g['snap'](g['state'](), tokens)
    modes = [l for l in r.stderr.splitlines() if any(k in l for k in ('starting clean','resuming','already up','stopping the previous'))][:3]
    print(json.dumps({'cycle': i, 'killed': svc, 'stop_rc': s.returncode, 'stop_s': ts, 'up_rc': r.returncode, 'up_s': tu, gate.split('=')[0]: gate.split('=')[-1],
      'back': after['pids'].get(svc) not in (None, victim), 'threads': [before['threads'], after['threads']],
      'old_signins_after': after['signins'], 'home_inode_same': before['home_inode']==after['home_inode'], 'signing_key_same': before['signing_key_inode']==after['signing_key_inode'],
      'up_said': modes, 'stop_said': s.stderr.strip().splitlines()[-1:] + s.stdout.strip().splitlines()[-1:]}), flush=True)
