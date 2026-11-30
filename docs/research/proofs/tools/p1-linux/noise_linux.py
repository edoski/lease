# N extra loopback TCP connections elsewhere on the machine: rows in /proc/net/tcp that are not the lease's
import socket, sys, time, resource
n = int(sys.argv[1]); resource.setrlimit(resource.RLIMIT_NOFILE, (2*n + 100, 2*n + 100))
ls = socket.socket(); ls.bind(("127.0.0.1", 0)); ls.listen(4096); keep = []
for _ in range(n):
    c = socket.create_connection(ls.getsockname()); a, _ = ls.accept(); keep += [c, a]
print('ready', flush=True); time.sleep(100000)
