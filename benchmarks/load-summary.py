#!/usr/bin/env python3
"""load-summary.py FILE [BASE]: tables of load.py results (one JSON object per line).

For each rate: medians over all rounds, the range of the 99th percentile, and in how
many rounds an engine had a lower 99th percentile than BASE (default docker), with
the p-value of a two-sided sign test.
"""
import json
import math
import statistics
import sys


def sign_test(a, b):
    wins, losses = sum(x < y for x, y in zip(a, b)), sum(x > y for x, y in zip(a, b))
    n = wins + losses
    tail = sum(math.comb(n, i) for i in range(min(wins, losses) + 1)) / 2**n
    return wins, min(1, 2 * tail)


def main():
    rows = [json.loads(line) for line in open(sys.argv[1]) if line.strip()]
    base = sys.argv[2] if len(sys.argv) > 2 else "docker"
    engines = sorted({r["engine"] for r in rows}, key=lambda e: (e != base, e))
    for log in sorted({r["access_log"] for r in rows}, reverse=True):
        for rate in sorted({r["rate"] for r in rows}, key=lambda r: r or math.inf):
            runs = {e: sorted((r for r in rows if (r["engine"], r["rate"], r["access_log"]) == (e, rate, log)),
                              key=lambda r: r["round"]) for e in engines}
            if not all(runs.values()):
                continue
            print(f"\n{rate or 'As many as possible'} requests/s, access log {'on' if log else 'off'}\n")
            print(f"| Engine | Requests/s | p50 ms | p99 ms | p99 range | p99.9 ms | Engine CPU | Lower p99 than {base} |")
            print("|---|---:|---:|---:|---:|---:|---:|---:|")
            for e in engines:
                def median(key):
                    return statistics.median(r[key] for r in runs[e])
                p99 = [r["p99"] for r in runs[e]]
                against = "-"
                if e != base:
                    wins, p = sign_test(p99, [r["p99"] for r in runs[base]])
                    against = f"{wins} of {len(p99)} (p={p:.3g})"
                print(f"| {e} | {median('rps'):,.0f} | {median('p50'):.2f} | {median('p99'):.2f} | "
                      f"{min(p99):.2f}-{max(p99):.2f} | {median('p999'):.2f} | {median('engine_cpu_percent'):.0f}% | {against} |")


if __name__ == "__main__":
    main()
