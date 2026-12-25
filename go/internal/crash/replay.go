//go:build linux

package main

import (
	"bufio"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"

	trak "github.com/desx/trak/go"
)

const page = 4096

// op is one system call on the file, or an ack to the caller.
type op struct {
	kind string // write, trunc, sync, badsync, ack
	off  int64
	data []byte
	n    int64 // trunc: size; ack: size acknowledged
	ver  int
}

var (
	reCall    = regexp.MustCompile(`^(?:\[pid\s+)?(\d+)\]?\s+(.*)$`)
	reResumed = regexp.MustCompile(`^<\.\.\. \w+ resumed>(.*)$`)
	reOpen    = regexp.MustCompile(`^openat\([^,]+, "([^"]*)", O_RDWR[^)]*\)\s*= (\d+)`) // the writer's, not a reader's
	rePwrite  = regexp.MustCompile(`^pwrite64\((\d+), "([^"]*)", \d+, (\d+)\)\s*= (-?\d+)`)
	reWrite   = regexp.MustCompile(`^write\(1, "([^"]*)", \d+\)\s*= \d+`)
	reTrunc   = regexp.MustCompile(`^ftruncate\((\d+), (\d+)\)\s*= 0`)
	reSync    = regexp.MustCompile(`^fsync\((\d+)\)\s*= (-?\d+)`)
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, `\x`, ""))
	must(err)
	return b
}

// trace reads the calls on the file with this base name from an strace -f -xx log.
func trace(log, base string) []op {
	f, err := os.Open(log)
	must(err)
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<28)
	pending := map[string]string{}
	fd := "-"
	var ops []op
	for sc.Scan() {
		m := reCall.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		pid, call := m[1], m[2]
		if s, ok := strings.CutSuffix(call, " <unfinished ...>"); ok {
			pending[pid] = s
			continue
		}
		if r := reResumed.FindStringSubmatch(call); r != nil {
			call = pending[pid] + r[1]
		}
		if m := reOpen.FindStringSubmatch(call); m != nil {
			if filepath.Base(string(unhex(m[1]))) == base {
				fd = m[2]
			}
		} else if m := rePwrite.FindStringSubmatch(call); m != nil && m[1] == fd && m[4] != "-1" {
			var off, n int64
			fmt.Sscan(m[3], &off)
			fmt.Sscan(m[4], &n)
			ops = append(ops, op{kind: "write", off: off, data: unhex(m[2])[:n]})
		} else if m := reTrunc.FindStringSubmatch(call); m != nil && m[1] == fd {
			o := op{kind: "trunc"}
			fmt.Sscan(m[2], &o.n)
			ops = append(ops, o)
		} else if m := reSync.FindStringSubmatch(call); m != nil && m[1] == fd {
			k := "sync"
			if m[2] != "0" {
				k = "badsync"
			}
			ops = append(ops, op{kind: k})
		} else if m := reWrite.FindStringSubmatch(call); m != nil {
			o := op{kind: "ack"}
			if _, err := fmt.Sscanf(string(unhex(m[1])), "ack %d %d", &o.ver, &o.n); err == nil {
				ops = append(ops, o)
			}
		}
	}
	must(sc.Err())
	return ops
}

func apply(b []byte, o op) []byte {
	switch o.kind {
	case "write":
		if n := int(o.off) + len(o.data); n > len(b) {
			b = append(b, make([]byte, n-len(b))...)
		}
		copy(b[o.off:], o.data)
	case "trunc":
		if int(o.n) <= len(b) {
			b = b[:o.n:o.n]
		} else {
			b = append(b, make([]byte, int(o.n)-len(b))...)
		}
	}
	return b
}

func pageOf(b []byte, p int) string {
	lo := min(p*page, len(b))
	s := string(b[lo:min(lo+page, len(b))])
	return s + strings.Repeat("\x00", page-len(s))
}

// window is what stands between two fsyncs: for each page touched its contents over
// time, the sizes the file had, and what was acknowledged by its end.
type window struct {
	base  []byte
	pages []int
	vers  [][]string
	sizes []int
	acked int64
	what  string
}

// states calls fn for every file a crash may leave: any page at any of its moments,
// with any of the sizes. Over max, it takes a random sample of max.
func (w *window) states(max int, r *rand.Rand, fn func([]byte)) (n int, all bool) {
	total := len(w.sizes)
	for _, v := range w.vers {
		if total *= len(v); total > max {
			break
		}
	}
	all = total <= max
	n = min(total, max)
	for i := 0; i < n; i++ {
		k := i
		few := r.Intn(2) == 0 // half of a sample lacks only a page or two
		choose := func(m int) int {
			if !all && few && r.Intn(len(w.pages)+1) > 0 {
				return m - 1
			}
			if !all {
				return r.Intn(m)
			}
			c := k % m
			k /= m
			return c
		}
		size := w.sizes[choose(len(w.sizes))]
		b := make([]byte, size)
		copy(b, w.base)
		for j, p := range w.pages {
			if s := w.vers[j][choose(len(w.vers[j]))]; p*page < size {
				copy(b[p*page:], s)
			}
		}
		fn(b)
	}
	return n, all
}

// replay LOG FILE MAX PER: rebuild what the disk may hold at each fsync, and open it.
// PER is how many windows of one page to pass over for each one tried.
func replay(a []string) {
	ops := trace(a[0], filepath.Base(a[1]))
	ref, err := os.ReadFile(a[1])
	must(err)
	max, per := atoi(a[2]), atoi(a[3])
	var disk, cache []byte // what is durable, and what the program sees
	var wins []*window
	var acked int64
	var now []op
	lost := map[int]bool{} // pages the kernel dropped at a failed fsync, clean in the cache
	small := 0
	flush := func(ok bool) {
		w := &window{base: disk, acked: acked, sizes: []int{len(disk)}}
		idx := map[int]int{}
		b := append([]byte(nil), cache...)
		for _, o := range now {
			lo, hi := 0, 0
			switch o.kind {
			case "write":
				lo, hi = int(o.off)/page, (int(o.off)+len(o.data)-1)/page+1
				w.what += fmt.Sprintf("write %d at %d; ", len(o.data), o.off)
			case "trunc":
				lo, hi = int(o.n)/page, (len(b)+page-1)/page
				w.what += fmt.Sprintf("truncate to %d; ", o.n)
			}
			b = apply(b, o)
			for p := lo; p < hi; p++ {
				if _, ok := idx[p]; !ok {
					idx[p] = len(w.pages)
					w.pages = append(w.pages, p)
					w.vers = append(w.vers, []string{pageOf(disk, p)})
				}
				w.vers[idx[p]] = append(w.vers[idx[p]], pageOf(b, p))
				delete(lost, p)
			}
			w.sizes = append(w.sizes, len(b))
		}
		if len(w.pages) > 1 || small%per == 0 {
			wins = append(wins, w)
		}
		if len(w.pages) <= 1 {
			small++
		}
		cache = b
		if ok {
			d := make([]byte, len(b))
			copy(d, b)
			for p := range lost { // still missing on disk, and nobody knows
				if p*page < len(d) {
					copy(d[p*page:], pageOf(disk, p))
				}
			}
			disk = d
		} else {
			for _, p := range w.pages {
				lost[p] = true
			}
			// The size is metadata, and may well be on the disk.
			d := make([]byte, len(b))
			copy(d, disk)
			disk = d
		}
		now = nil
	}
	for _, o := range ops {
		switch o.kind {
		case "sync":
			flush(true)
		case "badsync":
			flush(false)
		case "ack":
			acked = o.n
			if len(now) == 0 {
				// durable or not, it is promised from here on
				wins = append(wins, &window{base: disk, acked: acked, sizes: []int{len(disk)}, what: "nothing"})
				if len(disk) == len(cache) && equal(disk, cache) {
					wins = wins[:len(wins)-1]
				}
			}
		default:
			now = append(now, o)
		}
	}
	if len(now) > 0 {
		flush(true)
	}
	report(wins, ref, max)
}

func report(wins []*window, ref []byte, max int) {
	var mu sync.Mutex
	count := map[string]int{}
	bad := map[string]int{}
	example := map[string]string{}
	states, sampled := 0, 0
	jobs := make(chan int)
	var wg sync.WaitGroup
	dir, err := os.MkdirTemp("/dev/shm", "trak-crash")
	must(err)
	defer os.RemoveAll(dir)
	for k := 0; k < min(8, runtime.GOMAXPROCS(0)); k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			name := filepath.Join(dir, fmt.Sprint(k))
			for i := range jobs {
				w := wins[i]
				seen := map[string]bool{}
				n, all := w.states(max, rand.New(rand.NewSource(int64(i))), func(b []byte) {
					kind, detail := judge(name, b, ref, w.acked)
					mu.Lock()
					count[kind]++
					if !seen[kind] {
						seen[kind] = true
						bad[kind]++
					}
					if example[kind] == "" {
						example[kind] = fmt.Sprintf("acked %d; %.300s=> %s", w.acked, w.what, detail)
					}
					mu.Unlock()
				})
				mu.Lock()
				states += n
				if !all {
					sampled++
				}
				mu.Unlock()
			}
		}(k)
	}
	for i := range wins {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	fmt.Printf("%d windows between fsyncs (%d sampled), %d files\n", len(wins), sampled, states)
	var kinds []string
	for k := range count {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	for _, k := range kinds {
		fmt.Printf("  %-28s %7d files in %d windows\n", k, count[k], bad[k])
		if k != "ok" {
			fmt.Printf("      %s\n", example[k])
		}
	}
}

// judge opens one file a crash may leave, as a writer would after a restart.
func judge(name string, b, ref []byte, acked int64) (kind, detail string) {
	must(os.WriteFile(name, b, 0o600))
	w, err := open(name, false)
	if err != nil {
		if acked == 0 {
			return "refused, nothing acked yet", err.Error()
		}
		return "REFUSED by OpenWriter", err.Error()
	}
	size := w.Size()
	b, err = os.ReadFile(name) // an empty file was begun anew
	must(err)
	if size < acked {
		w.Close()
		return "LOST an acked append", fmt.Sprintf("ends at %d", size)
	}
	if size > int64(len(ref)) || !equal(b[:size], ref[:size]) {
		at := 0
		for at < min(len(ref), len(b)) && b[at] == ref[at] {
			at++
		}
		err := verify(w.File)
		w.Close()
		what := "WRONG BYTES accepted"
		if int64(at) < acked {
			what = "WRONG BYTES in acked data"
		}
		if e := trak.Check(name, nil); e == nil {
			what += ", check passes"
		} else {
			what += ", check fails"
		}
		return what, fmt.Sprintf("ends at %d, differs from %d: %v", size, at, err)
	}
	w.Close()
	return "ok", ""
}
