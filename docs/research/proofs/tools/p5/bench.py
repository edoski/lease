import subprocess, json, random, sys, time, os
B, S, N = sys.argv[1], sys.argv[2], int(sys.argv[3]); random.seed(7)
res = []
for i in range(N):
    time.sleep(random.choice([0, 0, 0.3, 0.9, 1.1, 1.6, 2.5]))
    out = subprocess.run([B, 'call', S, '{"op":"ping"}'], capture_output=True, text=True).stdout
    try: j = json.loads(out)
    except Exception: j = {'ok': False, 'raw': out}
    res.append(j)
ms = sorted(r.get('ms', 99999) for r in res); ok = sum(1 for r in res if r.get('ok'))
daemons = len({r.get('daemon') for r in res})
print(json.dumps({'calls': N, 'ok': ok, 'distinct_daemons': daemons, 'p50_ms': ms[len(ms)//2], 'p90_ms': ms[int(.9*(len(ms)-1))], 'max_ms': ms[-1], 'over_100ms': sum(m > 100 for m in ms)}))
