# Planted faults

`trak.mutants.json` holds the 55 small faults of the December 2026 mutation audit, made to compile
(f1, w30, c2 and vlq3 only broke the build there). `mutate.py` plants one at a time in the working tree,
runs its test, and takes it out again:

    python3 tools/mutation/mutate.py . tools/mutation/trak.mutants.json /tmp/out.jsonl [ID...]

Run it on build01 (`remote '…'`), and edit nothing while it runs: it changes the files in place.
An ID that is already in the results file is skipped, so a run that was cut off resumes.
