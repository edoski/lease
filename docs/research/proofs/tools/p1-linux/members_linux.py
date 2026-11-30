# 31 members shaped like the Mac's eve sandbox: 10 listeners holding 7 sockets each (1 listening, 3 connections both ends), 21 sleepers.
import socket, subprocess, sys, os, time, json
procs, ports = [], []
code = '''
import socket, sys, time
ls = socket.socket(); ls.bind(("127.0.0.1", 0)); ls.listen(64); print(ls.getsockname()[1], flush=True)
keep = []
for _ in range(3):
    c = socket.create_connection(("127.0.0.1", ls.getsockname()[1])); a, _ = ls.accept(); keep += [c, a]
time.sleep(100000)
'''
for i in range(10):
    p = subprocess.Popen([sys.executable, '-c', code], stdout=subprocess.PIPE, text=True)
    ports.append(int(p.stdout.readline())); procs.append(p)
for i in range(21): procs.append(subprocess.Popen(['sleep', '100000']))
json.dump({'members': [p.pid for p in procs], 'ports': ports, 'want': [p.pid for p in procs[:10]]}, open(os.path.expanduser('~/.lx/p1/members.json'), 'w'))
print('ready', flush=True); time.sleep(100000)
