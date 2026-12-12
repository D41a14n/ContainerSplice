#!/bin/bash
# usage: conditions.sh REPO COMMIT  -- failures of the old check in batches of 500, under different conditions
set -uo pipefail
cd "$1"; c=$(git rev-parse "$2^{commit}")
batch(){ local f=0 i; for ((i=0;i<500;i++)); do "$@" || f=$((f+1)); done; echo -n "$f "; }
normal(){ git rev-list --first-parent "$c" | grep -qx "$c"; }
grep_late(){ git rev-list --first-parent "$c" | { sleep 0.02; grep -qx "$c"; }; }
git_late(){ { sleep 0.02; exec git rev-list --first-parent "$c"; } | grep -qx "$c"; }
echo "cpus $(nproc) load $(cut -d' ' -f1-3 /proc/loadavg) commits $(git rev-list --first-parent "$c" | wc -l)"
echo -n "normal x10:     "; for k in {1..10}; do batch normal; done; echo
echo -n "grep 20ms late: "; for k in 1 2 3; do batch grep_late; done; echo
echo -n "git 20ms late:  "; for k in 1 2 3; do batch git_late; done; echo
export -f batch normal; export c
echo -n "one core:       "; for k in 1 2 3; do taskset -c 0 bash -c 'set -uo pipefail; batch normal'; done; echo
echo -n "two cores:      "; for k in 1 2 3; do taskset -c 0,1 bash -c 'set -uo pipefail; batch normal'; done; echo
p=(); for ((k=0;k<2*$(nproc);k++)); do (while :; do :; done) & p+=($!); done
echo -n "busy machine:   "; for k in 1 2 3; do batch normal; done; echo
kill "${p[@]}"; wait 2>/dev/null
echo -n "normal again:   "; for k in 1 2 3; do batch normal; done; echo
