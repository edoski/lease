import subprocess, json, random, sys, time
B, S, ROUNDS = sys.argv[1], sys.argv[2], int(sys.argv[3]); random.seed(11)
fails = 0; total = 0; worst = 0; daemons = set()
for k in range(ROUNDS):
    subprocess.run([B, 'call', S, '{"op":"ping"}'], capture_output=True)
    time.sleep(random.uniform(0.95, 1.15))   # around the daemon's idle exit at 1 s
    ps = [subprocess.Popen([B, 'call', S, '{"op":"ping"}'], stdout=subprocess.PIPE, text=True) for _ in range(20)]
    for p in ps:
        out = p.communicate()[0]; total += 1
        try:
            j = json.loads(out); worst = max(worst, j.get('ms', 0)); daemons.add(j.get('daemon'))
            if not j.get('ok'): fails += 1
        except Exception: fails += 1
print(json.dumps({'rounds': ROUNDS, 'calls': total, 'failed': fails, 'max_ms': worst, 'distinct_daemons': len(daemons)}))
