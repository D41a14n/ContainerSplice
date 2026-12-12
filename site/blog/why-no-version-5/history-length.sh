#!/bin/bash
# Failures per 1,000 runs of the old and the fixed check, by number of commits. Uses a temporary repository.
set -uo pipefail
d=$(mktemp -d) && cd "$d" || exit 1
trap 'rm -rf "$d"' EXIT
git init -q . && git config user.name test && git config user.email test
git config commit.gpgsign false; git config gc.auto 0
n=0
for t in ${LENGTHS:-1 2 4 6 8 10 12 15 20 30 50 100}; do
  while [ "$n" -lt "$t" ]; do git commit -q --allow-empty -m "$n"; n=$((n+1)); done
  c=$(git rev-parse HEAD); old=0; new=0
  for ((i=0; i<1000; i++)); do
    git rev-list --first-parent HEAD | grep -qx "$c" || old=$((old+1))
    git rev-list --first-parent HEAD | grep -x "$c" >/dev/null || new=$((new+1))
  done
  echo "commits=$t old=$old fixed=$new"
done
