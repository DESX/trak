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
}

type job struct {
	src, key string // the source, and its name in the cache
	done     string // the newest finished copy, or ""
	running  bool
	err      error
	again    time.Time // for an error that isn't the file's: when to try again
}

func newConverted(dir string) *converted {
	c := &converted{dir: dir, jobs: map[string]*job{}, one: make(chan struct{}, 1), retry: 30 * time.Second}
	// Folders of conversions that never finished, left by a server that stopped.
	if parts, _ := filepath.Glob(filepath.Join(dir, "*.part-*")); parts != nil {
		for _, p := range parts {
			if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) > 24*time.Hour {
				os.RemoveAll(p)
			}
		}
	}
	return c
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

// open opens a 2.0 copy of the 1.2 file at src, starting its conversion when there
// is none for the file as it is now. With no copy it returns nil and a message to
// show, and failed is true if the file itself can't be converted: then it is tried
// again only once the file changes.
func (c *converted) open(src string) (f *os.File, msg string, failed bool) {
	info, err := os.Stat(src)
	if err != nil {
		return nil, err.Error(), true
	}
	key := keyOf(src, info)
	c.mu.Lock()
	defer c.mu.Unlock() // held while the copy is opened, so that run can't delete it first
	j := c.jobs[src]
	if j == nil {
		j = &job{src: src}
		if _, err := os.Stat(filepath.Join(c.dir, key)); err == nil {
			j.key, j.done = key, filepath.Join(c.dir, key) // converted by an earlier run
		}
		c.jobs[src] = j
	}
	if !j.running && (j.key != key || j.err != nil && !j.again.IsZero() && time.Now().After(j.again)) {
		j.key, j.err, j.again, j.running = key, nil, time.Time{}, true
		c.busy.Add(1)
		go c.run(j)
	}
	if j.done != "" {
		if f, err := os.Open(j.done); err == nil {
			return f, "", false
		}
	}
	switch {
	case j.err != nil && j.again.IsZero():
		return nil, "this trak 1.2 file can't be shown, because it can't be converted to 2.0: " + j.err.Error(), true
	case j.err != nil:
		return nil, "this trak 1.2 file is being converted to 2.0 to be shown, which failed for now (" + j.err.Error() + "): it is tried again soon", false
	}
	return nil, "a trak 1.2 file, being converted to 2.0 to be shown: try again in a minute", false
}

// run converts j's file, after any conversion before it.
func (c *converted) run(j *job) {
	defer c.busy.Done()
	c.one <- struct{}{}
	defer func() { <-c.one }()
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
	// Copies of the same file, this run's or an earlier one's, are stale now.
	prefix := key[:strings.IndexByte(key, '-')+1]
	if old, _ := filepath.Glob(filepath.Join(c.dir, prefix+"*.trak")); old != nil {
		for _, o := range old {
			if o != name {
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
