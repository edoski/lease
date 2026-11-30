import subprocess, sys, json, re
root = sys.argv[1]
rows = {}
for line in subprocess.run(['ps','-Ao','pid=,ppid=,pgid=,command='],capture_output=True,text=True).stdout.splitlines():
    p = line.split(None,3)
    if len(p) < 3: continue
    rows[int(p[0])] = (int(p[1]), int(p[2]), p[3] if len(p)>3 else '')
# seeds: processes whose TMPDIR (from ps -E) is under root
seeds=set()
env = subprocess.run(['ps','-AEww','-o','pid=,command='],capture_output=True,text=True).stdout
for line in env.splitlines():
    m=re.match(r'\s*(\d+)\s(.*)',line)
    if m and ('TMPDIR='+root) in m.group(2): seeds.add(int(m.group(1)))
mem=set(seeds); changed=True
while changed:
    changed=False
    for pid,(ppid,pgid,_) in rows.items():
        if pid in mem: continue
        if ppid in mem or (pgid in mem and pgid!=pid):
            mem.add(pid); changed=True
print(json.dumps({"seeds":len(seeds),"members":sorted(mem)}))
for p in sorted(mem): print(p, rows[p][2][:110], file=sys.stderr)
