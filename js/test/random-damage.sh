#!/bin/sh
# The JS reader against the Go one on files spoiled at random, for a while:
#   sh js/test/random-damage.sh [SECONDS] [FILES PER ROUND] [FIRST SEED]
# Each round the Go test writes spoiled files and what the Go reader makes of them,
# and js/test/random.mjs reads them too. A round with a difference keeps its folder.
set -eu
cd "$(dirname "$0")/../.."
secs=${1:-60} per=${2:-300} seed=${3:-1}
end=$(( $(date +%s) + secs )) rounds=0 files=0 bad=0
while [ "$(date +%s)" -lt "$end" ]; do
  dir=$(mktemp -d)
  (cd go && TRAK_JS_CASES="$dir" TRAK_DAMAGE="$per" TRAK_SEED="$seed" go test -count=1 -run '^TestWriteJSCases$' . >/dev/null)
  if node js/test/random.mjs "$dir" >"$dir/report.txt" 2>&1; then
    rm -rf "$dir"
  else
    bad=$((bad + 1))
    echo "seed $seed: differences, kept in $dir:"
    head -40 "$dir/report.txt"
  fi
  rounds=$((rounds + 1)) files=$((files + per)) seed=$((seed + 1))
done
echo "$rounds rounds, $files files, $bad rounds with differences"
[ "$bad" -eq 0 ]
