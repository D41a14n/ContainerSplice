#!/bin/bash
# usage: storage.sh REPO COMMIT -- same commits stored packed and loose, on a quiet and on a busy machine
set -uo pipefail
src=$(cd "$1" && pwd); c=$(git -C "$src" rev-parse "$2^{commit}"); d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
git clone -q --bare --no-local "$src" "$d/packed"
git init -q --bare "$d/loose"; cat "$d"/packed/objects/pack/*.pack | git -C "$d/loose" unpack-objects -q
run(){ local f=0 i; for ((i=0;i<500;i++)); do git -C "$d/$1" rev-list --first-parent "$c" | grep -qx "$c" || f=$((f+1)); done; echo -n "$f "; }
echo "load $(cut -d' ' -f1 /proc/loadavg); loose: $(git -C "$d/loose" count-objects) ; packed: $(git -C "$d/packed" count-objects)"
all(){ for s in packed loose; do echo -n "$1 $s: "; for k in 1 2 3 4 5; do run $s; done; echo; done; }
all quiet
p=(); for ((k=0;k<2*$(nproc);k++)); do (while :; do :; done) & p+=($!); done
all busy; kill "${p[@]}"; wait 2>/dev/null
for s in packed loose; do for k in 1 2 3 4 5 6 7 8 9; do git -C "$d/$s" rev-list --first-parent "$c" >/dev/null; done
 echo -n "$s, time from first to last write (us, strace, median of 21): "; for k in {1..21}; do strace -ttt -e trace=write -o "$d/s" git -C "$d/$s" rev-list --first-parent "$c" | cat >/dev/null; awk '/write\(1,/{if(!a)a=$1;b=$1}END{printf "%d\n",(b-a)*1e6}' "$d/s"; done | sort -n | sed -n 11p; done
