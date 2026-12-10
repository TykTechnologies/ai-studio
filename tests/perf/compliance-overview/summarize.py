#!/usr/bin/env python3
"""Aggregate bench.sh rounds: summarize.py <root> <tagA> <tagB> [...]
Reads <root>/<tag>-r<N>-<win>/timings.tsv and prints, per window and row,
median [min-max] seconds for each tag over all rounds."""
import sys, glob, os, statistics as st, collections
root, tags = sys.argv[1], sys.argv[2:]
data = collections.defaultdict(list)  # (tag, win, mode, ep) -> [secs]
for tag in tags:
    for d in glob.glob(os.path.join(root, f"{tag}-r*-*d")):
        win = d.rsplit("-", 1)[1]
        with open(os.path.join(d, "timings.tsv")) as f:
            lines = f.read().splitlines()[1:]
        for line in lines:
            mode, run, ep, secs = line.split("\t")
            data[(tag, win, mode, ep)].append(float(secs))
rows = [("isolated", e) for e in ["summary", "high-risk-apps", "policy-violations", "budget-alerts", "errors"]] + \
       [("page", "first"), ("page", "all")]
def fmt(v):
    return "-" if not v else f"{st.median(v):.1f} [{min(v):.1f}-{max(v):.1f}] n={len(v)}"
for win in ["7d", "30d"]:
    print(f"\n{win}\t" + "\t".join(tags))
    for mode, ep in rows:
        print(f"{mode} {ep}\t" + "\t".join(fmt(data[(t, win, mode, ep)]) for t in tags))
