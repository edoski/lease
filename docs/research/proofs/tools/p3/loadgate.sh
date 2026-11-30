#!/bin/bash
# waits until the 1-minute load is at or below 24; prints the load it saw
while :; do l=$(sysctl -n vm.loadavg | awk '{print $2}'); if awk "BEGIN{exit !($l<=24)}"; then echo "load1=$l"; break; fi; echo "waiting: load1=$l" >&2; sleep 15; done
