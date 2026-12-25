#!/usr/bin/env python3
"""mutate.py ROOT MUTANTS.json RESULTS.jsonl [ID...] -- run each mutant (or the IDs named) against its test,
serially, in place.

MUTANTS.json: [{"id","file","find","replace","test","why"}]; `find` must occur exactly once in `file`
(add context until it does). `test` is a shell command run in ROOT; exit 0 = mutant survived.
Each mutant is applied, tested (timeout 600 s by default, or "timeout"), and reverted, so build caches stay warm.
Results already in RESULTS.jsonl are skipped, so a rerun resumes. Exit 2 if a baseline (mutant "id": "base") fails.
"""
import json, os, subprocess, sys, time
root, mfile, rfile = sys.argv[1:4]
only = set(sys.argv[4:])
done = set()
if os.path.exists(rfile):
    done = {json.loads(l)["id"] for l in open(rfile) if l.strip()}
out = open(rfile, "a")
for m in json.load(open(mfile)):
    if m["id"] in done or only and m["id"] not in only:
        continue
    path = os.path.join(root, m.get("file", "")) if m.get("file") else None
    orig = open(path).read() if path else None
    r = {"id": m["id"]}
    if path:
        n = orig.count(m["find"])
        if n != 1:
            r["status"] = f"bad-find({n})"; out.write(json.dumps(r) + "\n"); out.flush(); continue
        open(path, "w").write(orig.replace(m["find"], m["replace"], 1))
    t = time.time()
    try:
        p = subprocess.Popen(m["test"], shell=True, executable="/bin/bash", cwd=root, stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, text=True, start_new_session=True)
        try:
            o, _ = p.communicate(timeout=m.get("timeout", 600))
        except subprocess.TimeoutExpired:
            os.killpg(p.pid, 9); p.communicate(); raise
        r["status"] = "survived" if p.returncode == 0 else "killed"
        r["rc"] = p.returncode
        r["tail"] = o[-400:]
    except subprocess.TimeoutExpired:
        r["status"] = "timeout"
    finally:
        if path:
            open(path, "w").write(orig)
    r["secs"] = round(time.time() - t, 1)
    out.write(json.dumps(r) + "\n"); out.flush()
    print(r["id"], r["status"], r["secs"], flush=True)
    if m["id"] == "base" and r["status"] != "survived":
        print(r.get("tail", "")); sys.exit(2)
