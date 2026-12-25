package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/desx/trak/go/internal/convert"
)

// converted shows trak 1.2 files as 2.0: the viewer reads only 2.0, so the server
// converts a 1.2 file once, in the background, into a cache of its own, and
// serves the copy. A 1.2 file that changes is converted again; until the new copy
// is ready the old one is served. The served directory is never written to.
//
// Several servers may share the cache: each converts into a folder of its own, and
// moves the finished copy into place.
type converted struct {
	dir   string // the cache
	mu    sync.Mutex
	jobs  map[string]*job // a 1.2 file's real path → its conversion
	stale []string        // copies to delete, which were open when they became stale
	one   chan struct{}   // held by the one conversion running
	busy  sync.WaitGroup  // conversions queued or running
	retry time.Duration   // after a failure that isn't the file's

	opening func()        // for tests: called just before a copy is opened
	reading func()        // for tests: called just before the converter starts
	idle    time.Duration // see idle
}

type job struct {
	src, key string // the source, and its name in the cache
	done     string // the newest finished copy, or ""
	running  bool
	err      error
	again    time.Time // for an error that isn't the file's: when to try again
}

func newConverted(dir string) *converted {
	c := &converted{dir: dir, jobs: map[string]*job{}, one: make(chan struct{}, 1), retry: 30 * time.Second, idle: idle}
	c.clean()
	return c
}

// idle is how long a conversion's folder may go unwritten before it counts as left
// by a server that stopped: a conversion marks it all the time.
const idle = 10 * time.Minute

// clean removes what conversions that never finished left in the cache: folders, and
// the .part files of earlier versions of this server. One that is still written to
// may be another server's, at work. It also lets go of the copies of files that are
// gone. The cache has no limit of its own: its copies are about the size of the 1.2
// files served, which the person running the server chose.
func (c *converted) clean() {
	parts, _ := filepath.Glob(filepath.Join(c.dir, "*.part*"))
	for _, p := range parts {
		if time.Since(lastWrite(p)) > c.idle {
			os.RemoveAll(p)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for src, j := range c.jobs {
		if _, err := os.Stat(src); errors.Is(err, fs.ErrNotExist) && !j.running {
			if j.done != "" {
				c.stale = append(c.stale, j.done)
			}
			delete(c.jobs, src)
		}
	}
}

// lastWrite returns when a file, or anything in a folder, was last written.
func lastWrite(p string) time.Time {
	var last time.Time
	filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err == nil {
			if info, err := d.Info(); err == nil && info.ModTime().After(last) {
				last = info.ModTime()
			}
		}
		return nil
	})
	return last
}

// isOld reports whether the file at name is trak 1.x.
func isOld(name string) bool {
	f, err := os.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 8)
	n, _ := f.Read(head)
	return bytes.HasPrefix(head[:n], []byte("trak 1."))
}

// keyOf names the copy of src as it is now: the path's hash, which all its copies
// share, then the converter's version, the size and the time.
func keyOf(src string, info fs.FileInfo) string {
	sum := sha256.Sum256([]byte(src))
	return fmt.Sprintf("%s-v%d-%d-%d.trak", hex.EncodeToString(sum[:8]), convert.Version, info.Size(), info.ModTime().UnixNano())
}

// older reports whether the copy named a was made from an older state of its file
// than the one named b, or by an older converter. Names without a version are an
// earlier server's, and older than any.
func older(a, b string) bool {
	parse := func(k string) (v, t int64, ok bool) {
		var hash string
		var size int64
		_, err := fmt.Sscanf(strings.TrimSuffix(k, ".trak"), "%16s-v%d-%d-%d", &hash, &v, &size, &t)
		return v, t, err == nil
	}
	av, at, aok := parse(filepath.Base(a))
	bv, bt, bok := parse(filepath.Base(b))
	switch {
	case !aok || !bok:
		return !aok && bok
	case at != bt:
		return at < bt
	}
	return av < bv
}

// open opens a 2.0 copy of the 1.2 file at src, starting its conversion when there
// is none for the file as it is now. With no copy it returns nil and a message to
// show, and failed is true if the file itself can't be converted: then it is tried
// again only once the file changes.
func (c *converted) open(src string) (f *os.File, msg string, failed bool) {
	f, msg, failed, _ = c.openNow(src)
	return f, msg, failed
}

// openNow is open, and says too whether the copy is of the file as it is now, not one
// kept while the file is converted again.
func (c *converted) openNow(src string) (f *os.File, msg string, failed, now bool) {
	info, err := os.Stat(src)
	c.mu.Lock()
	defer c.mu.Unlock() // held while the copy is opened, so that run can't delete it first
	if err != nil {
		if j := c.jobs[src]; j != nil && j.done != "" && errors.Is(err, fs.ErrNotExist) {
			c.stale = append(c.stale, j.done) // its file is gone
			delete(c.jobs, src)
		}
		return nil, err.Error(), true, false
	}
	key := keyOf(src, info)
	j := c.jobs[src]
	if j == nil {
		j = &job{src: src}
		if _, err := os.Stat(filepath.Join(c.dir, key)); err == nil {
			j.key, j.done = key, filepath.Join(c.dir, key) // converted by an earlier run
		}
		c.jobs[src] = j
	}
	// Another server sharing the cache may have made the copy of the file as it is now.
	if now := filepath.Join(c.dir, key); !j.running && j.done != now {
		if f, err := os.Open(now); err == nil {
			if j.done != "" && older(j.done, now) {
				c.stale = append(c.stale, j.done)
			}
			j.key, j.done, j.err, j.again = key, now, nil, time.Time{}
			return f, "", false, true
		}
	}
	if j.done != "" {
		if c.opening != nil {
			c.opening()
		}
		f, err := os.Open(j.done)
		if err == nil {
			if !j.running && j.key != key {
				c.start(j, key)
			}
			return f, "", false, j.done == filepath.Join(c.dir, key)
		}
		// Gone: another server sharing the cache, or a person, deleted it.
		j.done = ""
		if !j.running {
			j.key = ""
		}
	}
	if !j.running && (j.key != key || j.err != nil && !j.again.IsZero() && time.Now().After(j.again)) {
		c.start(j, key)
	}
	switch {
	case j.err != nil && j.again.IsZero():
		return nil, "this trak 1.2 file can't be shown, because it can't be converted to 2.0: " + j.err.Error(), true, false
	case j.err != nil:
		return nil, "this trak 1.2 file is being converted to 2.0 to be shown, which failed for now (" + j.err.Error() + "): it is tried again soon", false, false
	}
	return nil, "a trak 1.2 file, being converted to 2.0 to be shown: try again in a minute", false, false
}

// start converts j's file as it is now, named key. Callers hold mu.
func (c *converted) start(j *job, key string) {
	j.key, j.err, j.again, j.running = key, nil, time.Time{}, true
	c.busy.Add(1)
	go c.run(j)
}

// run converts j's file, after any conversion before it.
func (c *converted) run(j *job) {
	defer c.busy.Done()
	c.one <- struct{}{}
	defer func() { <-c.one }()
	c.clean()
	c.mu.Lock()
	key := j.key
	c.mu.Unlock()
	name, err := c.convert(j.src, key)
	c.mu.Lock()
	defer c.mu.Unlock()
	j.running = false
	if err != nil {
		j.err = err
		if notTheFile(err) {
			j.again = time.Now().Add(c.retry)
		}
		return
	}
	// Older copies of the same file are stale now. A newer one, which another server
	// sharing the cache may have made since, is kept: that server serves it.
	prefix := key[:strings.IndexByte(key, '-')+1]
	if old, _ := filepath.Glob(filepath.Join(c.dir, prefix+"*.trak")); old != nil {
		for _, o := range old {
			if o != name && older(o, name) {
				c.stale = append(c.stale, o)
			}
		}
	}
	j.done = name
	// On Windows a copy that is open can't be deleted: it is tried again next time.
	kept := c.stale[:0]
	for _, s := range c.stale {
		if err := os.Remove(s); err != nil && !errors.Is(err, fs.ErrNotExist) {
			kept = append(kept, s)
		}
	}
	c.stale = kept
}

// notTheFile reports whether a conversion failed for a reason outside the 1.2 file,
// such as a full disk or a cache it can't write to, rather than what the file holds.
func notTheFile(err error) bool {
	var pe *fs.PathError
	var le *os.LinkError
	var se *os.SyscallError
	return errors.As(err, &pe) || errors.As(err, &le) || errors.As(err, &se)
}

func (c *converted) convert(src, key string) (string, error) {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return "", err
	}
	part, err := os.MkdirTemp(c.dir, key+".part-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(part)
	// The converter may read for a long time before it writes: the folder's time says
	// meanwhile that it is at work, so that no server's clean removes it.
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(c.idle / 10)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-t.C:
				os.Chtimes(part, now, now)
			}
		}
	}()
	if c.reading != nil {
		c.reading()
	}
	tmp := filepath.Join(part, "copy.trak")
	if _, err := convert.File(src, tmp); err != nil {
		return "", err
	}
	name := filepath.Join(c.dir, key)
	if err := os.Rename(tmp, name); err != nil {
		return "", err
	}
	return name, nil
}
