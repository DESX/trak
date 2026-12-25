#!/bin/sh
# run.sh: build the crash tests and run them all, on Linux with strace. From go/.
set -e
D=$(mktemp -d); trap 'rm -rf "$D"' EXIT
export CRASH_DIR=$D
go build -o "$D/crash" ./internal/crash
C=$D/crash
T="strace -f -xx -s 9999999 -e trace=openat,pwrite64,write,ftruncate,fsync"
rec() { # NAME SYNC MODE N BIG MAX PER: record a run, then replay it
	$T -o "$D/$1.log" "$C" work "$D/$1.trak" $2 $3 $4 $5 7 >"$D/$1.acks" 2>&1 || cat "$D/$1.acks"
	{ echo "== replay: $1 ($2 $3, $4 steps, texts to $5)"; "$C" replay "$D/$1.log" "$D/$1.trak" $6 $7; } >"$D/out.$1" 2>&1
}
bad() { # NAME MODE WHEN: one fsync fails
	$T -e inject=fsync:error=EIO:delay_enter=60000:when=$3 -o "$D/$1.log" "$C" eio "$D/$1.trak" $2 >/dev/null 2>"$D/$1.err" || true
	{ echo "== fsync fails: $2"; cat "$D/$1.err"; "$C" replay "$D/$1.log" "$D/$1.trak" 512 1; } >"$D/out.$1" 2>&1
}
rec small sync one 300 400 512 1 & rec large sync one 150 12000 512 1 &
rec group sync group 100 6000 512 1 & rec bulk sync bulk 60 8000 512 1 &
wait
rec index sync one 4300 60 512 200 & rec big sync biggroup 6 0 300 1 & rec nosync nosync mix 60 8000 4000 1 &
bad eio1 one 6 & bad eio2 group 6 & bad eio3 one 9 & bad eio4 one 11 & bad eio5 one 13 &
wait
for m in one group bulk mix; do for s in sync nosync; do "$C" kill ${SECS:-15} $s $m >"$D/out.kill-$m-$s" 2>&1 & done; done
wait
"$C" torn >"$D/out.torn" 2>&1 & "$C" torn zeros >"$D/out.zeros" 2>&1 & "$C" lock ${SECS:-15} >"$D/out.lock" 2>&1 &
"$C" follow ${SECS:-15} >"$D/out.follow" 2>&1 &
"$C" copy ${SECS:-15} mix 4096 >"$D/out.copy1" 2>&1 & "$C" copy ${SECS:-15} biggroup 131072 >"$D/out.copy2" 2>&1 &
wait
for m in one group bulk; do "$C" full 3000 nosync $m >"$D/out.full-$m" 2>&1 & done
"$C" full 3000 sync mix >"$D/out.full-mix" 2>&1 & "$C" bulkloss >"$D/out.bulkloss" 2>&1 & "$C" stale >"$D/out.stale" 2>&1 &
wait
cat "$D"/out.*
