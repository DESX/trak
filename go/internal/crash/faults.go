//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	trak "github.com/desx/trak/go"
)

func temp() string {
	d, err := os.MkdirTemp(os.Getenv("CRASH_DIR"), "crash")
	must(err)
	return d
}

func tally(m map[string]int, first map[string]string, k, detail string) {
	m[k]++
	if first[k] == "" {
		first[k] = detail
	}
}

func show(m map[string]int, first map[string]string) {
	for k, n := range m {
		fmt.Printf("  %-34s %6d  %s\n", k, n, first[k])
	}
}

// kill SECONDS SYNC MODE: kill -9 a writer at random moments, again and again on the
// same file, and compare with what it acknowledged.
func kill(a []string) {
	dir := temp()
	defer os.RemoveAll(dir)
	r := rand.New(rand.NewSource(1))
	end := time.Now().Add(time.Duration(atoi(a[0])) * time.Second)
	res, first := map[string]int{}, map[string]string{}
	acks, torn := 0, 0
	name := filepath.Join(dir, "k.trak")
	for i := 0; time.Now().Before(end); i++ {
		if st, err := os.Stat(name); err == nil && st.Size() > 3<<20 {
			os.Remove(name)
		}
		c := exec.Command(os.Args[0], "work", name, a[1], a[2], "0", "300000", fmt.Sprint(i))
		out, err := c.StdoutPipe()
		must(err)
		must(c.Start())
		time.AfterFunc(time.Duration(r.Intn(40000))*time.Microsecond, func() { c.Process.Kill() })
		var ver, size, v, s int64
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if _, err := fmt.Sscanf(sc.Text(), "ack %d %d", &v, &s); err == nil {
				ver, size = v, s
				acks++
			} else {
				tally(res, first, "writer said", sc.Text())
			}
		}
		c.Wait()
		st, err := os.Stat(name)
		if err != nil {
			continue // killed before it began
		}
		w, err := open(name, false)
		if err != nil {
			tally(res, first, "REFUSED", err.Error())
			os.Remove(name)
			continue
		}
		if w.Size() < st.Size() {
			torn++
		}
		switch {
		case int64(w.Version()) < ver:
			tally(res, first, "LOST", fmt.Sprintf("acked %d at %d, has %d", ver, size, w.Version()))
		default:
			if err := verify(w.File); err != nil {
				tally(res, first, "WRONG", err.Error())
			} else if err := trak.Check(name, nil); err != nil {
				tally(res, first, "CHECK", err.Error())
			} else {
				tally(res, first, "ok", "")
			}
		}
		w.Close()
	}
	fmt.Printf("kill -9, %s %s: %d acks, %d torn ends cut\n", a[1], a[2], acks, torn)
	show(res, first)
}

// torn [zeros]: cut a file at every byte and open it, as a writer and as a reader.
// With zeros, the file keeps the size it was to have, as when that reaches the disk
// before the data does.
func torn(a []string) {
	dir := temp()
	defer os.RemoveAll(dir)
	name := filepath.Join(dir, "t.trak")
	w, err := open(name, false)
	must(err)
	r := rand.New(rand.NewSource(3))
	type rec struct{ end, group int64 }
	var ends []rec // where the file may end, and nowhere else
	ends = append(ends, rec{w.Size(), 0})
	for w.Size() < 60000 {
		v := w.Version()
		mode := []string{"one", "group", "bulk"}[r.Intn(3)]
		must(step(w, r, mode, 3000))
		if mode != "group" {
			for v++; v < w.Version(); v++ {
				x, err := w.Record(v)
				must(err)
				ends = append(ends, rec{end: x.End})
			}
		}
		ends = append(ends, rec{end: w.Size()})
	}
	must(w.Close())
	full, err := os.ReadFile(name)
	must(err)
	res, first := map[string]int{}, map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for k := 0; k < 8; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			f := filepath.Join(dir, fmt.Sprint(k))
			for n := k; n <= len(full); n += 8 {
				b := append([]byte(nil), full[:n]...)
				if len(a) > 0 {
					for _, e := range ends {
						if e.end > int64(n) {
							b = append(b, make([]byte, e.end-int64(n))...)
							break
						}
					}
				}
				must(os.WriteFile(f, b, 0o600))
				want := int64(0)
				for _, e := range ends {
					if e.end <= int64(n) {
						want = e.end
					}
				}
				kind, detail := "ok", ""
				if want > 0 {
					if x, err := trak.Open(f); err != nil {
						kind, detail = "READER REFUSED", err.Error()
					} else {
						if x.Size() != want || x.Damage() != nil {
							kind, detail = "READER WRONG", fmt.Sprint(n, x.Size(), want, x.Damage())
						}
						x.Close()
					}
				}
				w, err := open(f, false)
				switch {
				case err != nil:
					kind, detail = "WRITER REFUSED", fmt.Sprint(n, err)
				case want > 0 && w.Size() != want:
					kind, detail = "WRITER WRONG", fmt.Sprint(n, w.Size(), want)
				}
				if err == nil {
					w.Close()
				}
				mu.Lock()
				tally(res, first, kind, detail)
				mu.Unlock()
			}
		}(k)
	}
	wg.Wait()
	fmt.Printf("torn at every byte of %d %v\n", len(full), a)
	show(res, first)
}

// full LIMIT SYNC MODE: the file can't grow past LIMIT. The write that meets it is
// cut short by the kernel and the next fails. Then the limit is lifted.
func full(a []string) {
	signal.Ignore(syscall.SIGXFSZ)
	dir := temp()
	defer os.RemoveAll(dir)
	res, first := map[string]int{}, map[string]string{}
	base := atoi(a[0])
	var old syscall.Rlimit
	must(syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old))
	for i := 0; i < 300; i++ {
		name := filepath.Join(dir, fmt.Sprint(i))
		w, err := open(name, a[1] == "sync")
		must(err)
		must(syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: uint64(base + i*137), Max: old.Max}))
		r := rand.New(rand.NewSource(int64(i)))
		acked := w.Version()
		for err == nil {
			if err = step(w, r, a[2], 9000); err == nil {
				acked = w.Version()
			}
		}
		again := step(w, r, "one", 100) // may or may not fit
		if again == nil {
			acked = w.Version()
		}
		must(syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old))
		kind, detail := "ok, writer goes on", ""
		if err := step(w, r, "one", 100); err != nil {
			kind, detail = "ok, writer stopped until reopened", err.Error()
		} else {
			acked = w.Version()
		}
		w.Close()
		if f, err := trak.Open(name); err != nil {
			kind, detail = "UNREADABLE", err.Error()
		} else if f.Version() < acked {
			kind, detail = "LOST", fmt.Sprint(f.Version(), " of ", acked)
		} else {
			f.Close()
			if err := reopen(name); err != nil {
				kind, detail = "BAD AFTER REOPEN", err.Error()
			}
		}
		tally(res, first, kind, detail)
	}
	fmt.Printf("file size limit, %s %s\n", a[1], a[2])
	show(res, first)
}

// eio FILE MODE: run under strace with an fsync that fails once. After an error the
// file is closed and opened again, as a service that restarts does. A reader stays.
func eio(a []string) {
	w, err := open(a[0], true)
	must(err)
	ack := func() {
		rec, err := w.Record(w.Version())
		must(err)
		fmt.Printf("ack %d %d\n", w.Version(), rec.End)
	}
	r := rand.New(rand.NewSource(5))
	must(step(w, r, "one", 100))
	ack()
	f, err := trak.Open(a[0])
	must(err)
	var mu sync.Mutex
	most := uint64(0) // the last version the reader saw
	seen := func() uint64 { mu.Lock(); defer mu.Unlock(); return most }
	quit := make(chan bool)
	go func() { // as a viewer beside the service
		for {
			select {
			case <-quit:
				return
			case <-time.After(time.Millisecond):
			}
			f.Refresh()
			mu.Lock()
			most = max(most, f.Version())
			mu.Unlock()
		}
	}()
	for i := 0; i < 12; i++ {
		v := w.Version()
		err := step(w, r, a[1], 6000)
		if err == nil {
			ack()
			continue
		}
		f.Refresh()
		_, next := w.Append("t", turn(1, 1, 1, 10))
		fmt.Fprintf(os.Stderr, "step after version %d failed: %v; a reader has seen %d; the next append: %v\n", v, err, seen(), next)
		w.Close()
		w, err = open(a[0], true)
		must(err)
		fmt.Fprintf(os.Stderr, "reopened at version %d\n", w.Version())
	}
	close(quit)
	ok, err := f.Refresh()
	fmt.Fprintf(os.Stderr, "at the end: writer at %d, the reader at %d (Refresh %v %v, Damage %v), reader's contents: %v\n",
		w.Version(), f.Version(), ok, err, f.Damage(), verify(f))
	must(w.Close())
	fmt.Fprintf(os.Stderr, "check: %v\n", trak.Check(a[0], nil))
}

// lock SECONDS: eight processes open, append and close, or are killed, on one file.
func lock(a []string) {
	if len(a) == 2 { // a child
		for i := 0; ; i++ {
			w, err := open(a[1], false)
			if errors.Is(err, trak.ErrLocked) {
				time.Sleep(50 * time.Microsecond)
				continue
			}
			if err != nil {
				fmt.Println("open:", err)
				os.Exit(1)
			}
			for j := 0; j < 5; j++ {
				if err := step(w, rand.New(rand.NewSource(int64(i))), "mix", 3000); err != nil {
					fmt.Println("append:", err)
					os.Exit(1)
				}
				fmt.Printf("ack %d\n", w.Version())
			}
			w.Close()
			time.Sleep(50 * time.Microsecond)
		}
	}
	dir := temp()
	defer os.RemoveAll(dir)
	name := filepath.Join(dir, "l.trak")
	end := time.Now().Add(time.Duration(atoi(a[0])) * time.Second)
	var mu sync.Mutex
	most, errs, turns, kills := 0, map[string]int{}, 0, 0
	var wg sync.WaitGroup
	for k := 0; k < 8; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			r := rand.New(rand.NewSource(int64(k)))
			for time.Now().Before(end) {
				c := exec.Command(os.Args[0], "lock", "child", name)
				out, _ := c.StdoutPipe()
				must(c.Start())
				time.AfterFunc(time.Duration(50+r.Intn(300))*time.Millisecond, func() { c.Process.Kill() })
				sc := bufio.NewScanner(out)
				for sc.Scan() {
					v := 0
					mu.Lock()
					if _, err := fmt.Sscanf(sc.Text(), "ack %d", &v); err != nil {
						errs[sc.Text()]++
					} else {
						most = max(most, v)
						turns++
					}
					mu.Unlock()
				}
				c.Wait()
				kills++
			}
		}(k)
	}
	wg.Wait()
	w, err := open(name, false)
	must(err)
	fmt.Printf("8 writers on one file: %d steps, %d kills, last ack %d, file at %d, errors %v, contents %v, check ", turns, kills, most, w.Version(), errs, verify(w.File))
	w.Close()
	fmt.Println(trak.Check(name, nil))
}

// follow SECONDS: readers open, refresh and read while a writer is killed in the
// middle of writes and the next one cuts off what it left.
func follow(a []string) {
	dir := temp()
	defer os.RemoveAll(dir)
	name := filepath.Join(dir, "f.trak")
	w, err := open(name, false)
	must(err)
	must(w.Close())
	ctx, stop := context.WithTimeout(context.Background(), time.Duration(atoi(a[0]))*time.Second)
	defer stop()
	var mu sync.Mutex
	res, first := map[string]int{}, map[string]string{}
	add := func(k, d string) { mu.Lock(); tally(res, first, k, d); mu.Unlock() }
	var wg sync.WaitGroup
	var longs []*trak.File
	for k := 0; k < 3; k++ {
		f, err := trak.Open(name)
		must(err)
		longs = append(longs, f)
		wg.Add(2)
		go func() { // follows
			defer wg.Done()
			for ctx.Err() == nil {
				before := f.Version()
				if _, err := f.Refresh(); err != nil {
					add("refresh error", err.Error())
				}
				for v := before + 1; v <= f.Version(); v++ {
					if s, err := read(f, v); err != nil || !strings.HasPrefix(s, fmt.Sprintf("v%d ", v)) {
						add("FOLLOWER READ WRONG", fmt.Sprintf("version %d: %.30q %v", v, s, err))
					}
				}
				if err := f.Damage(); err != nil {
					add("follower: false Damage", err.Error())
				}
				add("refresh", "")
			}
		}()
		go func() { // opens anew
			defer wg.Done()
			for ctx.Err() == nil {
				f, err := trak.Open(name)
				if err != nil {
					add("open error", err.Error())
					continue
				}
				if err := f.Damage(); err != nil {
					add("new reader: false Damage", err.Error())
				}
				if v := f.Version(); v > 0 {
					if s, err := read(f, v); err != nil || !strings.HasPrefix(s, fmt.Sprintf("v%d ", v)) {
						add("NEW READER READ WRONG", fmt.Sprintf("version %d: %.30q %v", v, s, err))
					}
				}
				add("open", "")
				f.Close()
			}
		}()
	}
	r := rand.New(rand.NewSource(9))
	last := uint64(0)
	for i := 0; ctx.Err() == nil; i++ {
		w, err := open(name, false)
		if err != nil {
			add("WRITER REFUSED", err.Error())
			break
		}
		for j := r.Intn(6); j >= 0; j-- {
			must(step(w, r, "mix", 20000))
		}
		last = w.Version()
		v, size := last, w.Size()
		// A write cut short: the first part of the next append, made elsewhere.
		w.Close()
		b, err := os.ReadFile(name)
		must(err)
		tmp := filepath.Join(dir, "next")
		must(os.WriteFile(tmp, b, 0o600))
		x, err := open(tmp, false)
		must(err)
		_, err = x.Append("t", turn(v+1, v+1, v+1, 10+r.Intn(20000)))
		must(err)
		x.Close()
		b, err = os.ReadFile(tmp)
		must(err)
		part := b[size:]
		h, err := os.OpenFile(name, os.O_WRONLY, 0)
		must(err)
		_, err = h.WriteAt(part[:r.Intn(len(part))], size)
		must(err)
		h.Close()
		add("torn ends cut by a writer", "")
	}
	<-ctx.Done()
	wg.Wait()
	for _, f := range longs {
		f.Refresh()
		if f.Version() != last {
			add("FOLLOWER STUCK", fmt.Sprintf("at %d of %d", f.Version(), last))
		}
	}
	fmt.Println("readers beside writers that die")
	show(res, first)
}

// copying SECONDS MODE CHUNK: copy a file piece by piece while it is written.
func copying(a []string) {
	dir := temp()
	defer os.RemoveAll(dir)
	name := filepath.Join(dir, "c.trak")
	w, err := open(name, false)
	must(err)
	end := time.Now().Add(time.Duration(atoi(a[0])) * time.Second)
	chunk := atoi(a[2])
	stop := make(chan bool)
	done := make(chan bool)
	go func() {
		defer close(done)
		r := rand.New(rand.NewSource(2))
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			mode := a[1]
			if mode == "biggroup" && i%3 != 0 {
				mode = "one"
			}
			must(step(w, r, mode, 30000))
			if w.Size() > 12<<20 {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	res, first := map[string]int{}, map[string]string{}
	cp := filepath.Join(dir, "copy")
	for time.Now().Before(end) {
		before, err := trak.Open(name) // w itself also counts what a Bulk holds
		must(err)
		base := before.Version()
		before.Close()
		in, err := os.Open(name)
		must(err)
		out, err := os.Create(cp)
		must(err)
		buf := make([]byte, chunk)
		for {
			n, err := in.Read(buf)
			out.Write(buf[:n])
			if err == io.EOF {
				break
			}
			must(err)
		}
		in.Close()
		out.Close()
		c, err := open(cp, false)
		if err != nil {
			tally(res, first, "COPY REFUSED", err.Error())
			continue
		}
		kind, detail := "ok", ""
		if c.Version() < base {
			kind, detail = "COPY LACKS", fmt.Sprint(c.Version(), " of ", base)
		} else if v := c.Version(); v > 0 {
			if s, err := read(c.File, v); err != nil || !strings.HasPrefix(s, fmt.Sprintf("v%d ", v)) {
				kind, detail = "COPY WRONG", fmt.Sprint(err)
			}
		}
		c.Close()
		if err := trak.Check(cp, nil); err != nil {
			kind, detail = "COPY FAILS CHECK", err.Error()
		}
		tally(res, first, kind, detail)
	}
	close(stop)
	<-done
	w.Close()
	fmt.Printf("copied while written, %s, pieces of %d\n", a[1], chunk)
	show(res, first)
}

// bulkloss: an Append that returns while another goroutine is in Bulk, then kill -9.
// With "batch", in Batch instead, which makes it wait until the batch is written.
func bulkloss(a []string) {
	batch := len(a) > 0 && a[len(a)-1] == "batch"
	if batch {
		a = a[:len(a)-1]
	}
	if len(a) == 2 {
		w, err := open(a[1], true)
		must(err)
		in, hold := make(chan bool), make(chan bool)
		if batch {
			go w.Batch(func(*trak.Batch) error { close(in); time.Sleep(100 * time.Millisecond); return nil })
		} else {
			go w.Bulk(func() error { close(in); <-hold; return nil })
		}
		<-in
		x, err := w.Append("t", turn(1, 1, 1, 50))
		fmt.Printf("Append with Sync on returned version %d, error %v\n", x.Version, err)
		err = w.Together(func(g *trak.Group) error { _, err := g.Append("t", turn(2, 2, 2, 50)); return err })
		fmt.Printf("Together returned %v; the writer is at version %d\n", err, w.Version())
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	dir := temp()
	defer os.RemoveAll(dir)
	name := filepath.Join(dir, "b.trak")
	var out bytes.Buffer
	args := []string{"bulkloss", "child", name}
	what := "Bulk"
	if batch {
		args, what = append(args, "batch"), "Batch"
	}
	c := exec.Command(os.Args[0], args...)
	c.Stdout, c.Stderr = &out, &out
	c.Run()
	fmt.Printf("an append beside a %s\n%s", what, out.String())
	f, err := trak.Open(name)
	must(err)
	fmt.Printf("after kill -9 the file is at version %d\n", f.Version())
}

// stale: a copy that read the end of a big group before its last mark was set, and
// the rest of the file after.
func stale(a []string) {
	dir := temp()
	defer os.RemoveAll(dir)
	name := filepath.Join(dir, "s.trak")
	w, err := open(name, false)
	must(err)
	r := rand.New(rand.NewSource(1))
	must(step(w, r, "one", 100))
	must(step(w, r, "biggroup", 0))
	x, err := w.Record(w.Version())
	must(err)
	must(step(w, r, "one", 100))
	must(w.Close())
	b, err := os.ReadFile(name)
	must(err)
	b[x.Footer+1] = '&'
	must(os.WriteFile(name, b, 0o600))
	f, err := trak.Open(name)
	must(err)
	fmt.Printf("a copy with a big group's mark from before it was set: version %d of 4, Damage: %v\n", f.Version(), f.Damage())
	_, err = open(name, false)
	fmt.Println("OpenWriter:", err)
}
