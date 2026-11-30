#!/bin/bash
# agent.sh <throttle|none> : (re)load the throwaway LaunchAgent with a ThrottleInterval, or none
U=gui/$(id -u); L=dev.lease.proof.p5; P=~/.lx/p5/$L.plist
launchctl bootout $U/$L 2>/dev/null; sleep 1
/usr/libexec/PlistBuddy -c "Delete :ThrottleInterval" $P 2>/dev/null
[ "$1" != none ] && /usr/libexec/PlistBuddy -c "Add :ThrottleInterval integer $1" $P
launchctl bootstrap $U $P && echo "loaded ThrottleInterval=$1"
