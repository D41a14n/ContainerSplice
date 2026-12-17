#!/usr/bin/env python3
"""Summarise bench v3 timings (standard library only).

    python3 bench/v3/analyze.py OUTDIR

Per app and tool: n, median, IQR, the 95% confidence interval of the median (order statistics), failed runs, uploads per
run, and drift (Spearman rho of time against run order; |rho| > 0.4 is flagged). Per app, the two like-for-like pairs
docker-first / ctrsp-first and docker-again / ctrsp-again: ratio of medians with a 95% percentile bootstrap interval
(10,000 resamples, seed 1). Warm-up rows (warmup=1) are ignored.
"""
import csv
import math
import random
import statistics
import sys
from pathlib import Path

PAIRS = [("first", "docker-first", "ctrsp-first"), ("again", "docker-again", "ctrsp-again")]


def median_ci(xs):
    xs = sorted(xs)
    n = len(xs)
    # ranks j..k with P(Binomial(n, 0.5) in [j, k-1]) >= 0.95
    best = None
    for j in range(n // 2, -1, -1):
        k = n - j
        p = sum(math.comb(n, i) for i in range(j, k)) / 2 ** n
        if p >= 0.95:
            best = (j, k)
            break
    if best is None or best[0] == 0:
        return xs[0], xs[-1]
    return xs[best[0] - 1], xs[best[1] - 1]


def spearman(xs):
    n = len(xs)
    if n < 3:
        return 0.0
    ranks = {v: i for i, v in enumerate(sorted(range(n), key=lambda i: xs[i]))}
    r = [ranks[i] for i in range(n)]
    d2 = sum((r[i] - i) ** 2 for i in range(n))
    return 1 - 6 * d2 / (n * (n * n - 1))


def boot_ratio(a, b, rng, reps=10000):
    vals = sorted(statistics.median(rng.choices(a, k=len(a))) / statistics.median(rng.choices(b, k=len(b))) for _ in range(reps))
    return vals[int(0.025 * reps)], vals[int(0.975 * reps) - 1]


def main():
    out = Path(sys.argv[1])
    rows = list(csv.DictReader((out / "timings.tsv").open(), delimiter="\t"))
    data, fails, ups = {}, {}, {}
    for r in rows:
        if r["warmup"] == "1":
            continue
        key = (r["app"], r["tool"])
        if r["rc"] != "0":
            fails[key] = fails.get(key, 0) + 1
            continue
        data.setdefault(key, []).append(float(r["seconds"]))
        if r["uploads"] not in ("", "NA"):
            ups.setdefault(key, []).append(int(r["uploads"]))
    apps = sorted({k[0] for k in data})
    print("# bench v3 report: %s\n" % out.name)
    print("| app | tool | n | median s | IQR | 95% CI of median | failed | uploads/run (min-max) | drift rho |")
    print("|---|---|---:|---:|---|---|---:|---|---:|")
    for app in apps:
        for tool in ("docker-first", "ctrsp-first", "docker-again", "ctrsp-again"):
            xs = data.get((app, tool), [])
            if not xs:
                continue
            q = statistics.quantiles(xs, n=4) if len(xs) > 1 else [xs[0]] * 3
            lo, hi = median_ci(xs)
            u = ups.get((app, tool))
            rho = spearman(xs)
            print("| %s | %s | %d | %.3f | %.3f-%.3f | %.3f-%.3f | %d | %s | %+.2f%s |" % (
                app, tool, len(xs), statistics.median(xs), q[0], q[2], lo, hi, fails.get((app, tool), 0),
                "%d-%d" % (min(u), max(u)) if u else "n/a", rho, " DRIFT" if abs(rho) > 0.4 else ""))
    print("\n| app | pair | docker median / ctrsp median | 95% bootstrap interval |")
    print("|---|---|---:|---|")
    rng = random.Random(1)
    for app in apps:
        for name, d, c in PAIRS:
            if (app, d) in data and (app, c) in data:
                a, b = data[(app, d)], data[(app, c)]
                lo, hi = boot_ratio(a, b, rng)
                print("| %s | %s | %.2f | %.2f-%.2f |" % (app, name, statistics.median(a) / statistics.median(b), lo, hi))


if __name__ == "__main__":
    main()
