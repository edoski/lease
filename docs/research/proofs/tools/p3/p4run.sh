#!/bin/bash
r=$1; root=~/.lx/p4/$r
pre=$(~/.lx/tools/loadgate.sh); mp=$(memory_pressure | tail -1 | awk '{print $NF}')
s=$(python3 -c 'import time;print(time.time())')
~/.lx/tools/eve.sh $root up --pg --api --findings-next --seed --instance 61 > $root.out 2> $root.err; rc=$?
e=$(python3 -c 'import time;print(time.time())')
post=$(sysctl -n vm.loadavg | awk '{print $2}')
echo "run=$r rc=$rc wall=$(python3 -c "print(round($e-$s,1))")s $pre load_after=$post memfree=$mp"
