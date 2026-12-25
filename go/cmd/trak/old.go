package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/desx/trak/go/internal/convert"
)

// converted shows trak 1.2 files as 2.0: the viewer reads only 2.0, so the server
// converts a 1.2 file once, in the background, into a cache of its own, and
// serves the copy. A 1.2 file that changes is converted again; until the new copy
// is ready the old one is served. The served directory is never written to.
type converted struct {
	dir  string // the cache
	mu   sync.Mutex
	jobs map[string]*job // a 1.2 file's real path → its conversion
	one  chan struct{}   // held by the one conversion running
	busy sync.WaitGroup  // conversions queued or running
}

type job struct {
	src, key string // the source, and its size and time as the copy's name
	done     string // the newest finished copy, or ""
	running  bool
	err      error
}

func newConverted(dir string) *converted {
	return &converted{dir: dir, jobs: map[string]*job{}, one: make(chan struct{}, 1)}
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

// copyOf returns the path of a 2.0 copy of the 1.2 file at src, starting its
// conversion when there is none for the file as it is now. With no copy it returns
// "" and a message to show, and failed is true if the conversion failed: then it
// is tried again only once the file changes.
func (c *converted) copyOf(src string) (copy, msg string, failed bool) {
	info, err := os.Stat(src)
	if err != nil {
		return "", err.Error(), true
	}
	sum := sha256.Sum256([]byte(src))
	key := fmt.Sprintf("%s-%d-%d.trak", hex.EncodeToString(sum[:8]), info.Size(), info.ModTime().UnixNano())
	c.mu.Lock()
	defer c.mu.Unlock()
	j := c.jobs[src]
	if j == nil {
		j = &job{src: src}
		if _, err := os.Stat(filepath.Join(c.dir, key)); err == nil {
			j.key, j.done = key, filepath.Join(c.dir, key) // converted by an earlier run
		}
		c.jobs[src] = j
	}
	if j.key != key && !j.running {
		j.key, j.err, j.running = key, nil, true
		c.busy.Add(1)
		go c.run(j)
	}
	switch {
	case j.done != "":
		return j.done, "", false
	case j.err != nil:
		return "", "this trak 1.2 file can't be shown, because it can't be converted to 2.0: " + j.err.Error(), true
	}
	return "", "a trak 1.2 file, being converted to 2.0 to be shown: try again in a minute", false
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
		return
	}
	if j.done != "" && j.done != name {
		os.Remove(j.done)
	}
	j.done = name
}

func (c *converted) convert(src, key string) (string, error) {
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return "", err
	}
	name := filepath.Join(c.dir, key)
	tmp := name + ".part"
	os.Remove(tmp)
	if _, err := convert.File(src, tmp); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, name); err != nil {
		os.Remove(tmp)
		return "", err
	}
	// An earlier run's copies of the same file are stale now.
	prefix := key[:strings.IndexByte(key, '-')+1]
	if old, _ := filepath.Glob(filepath.Join(c.dir, prefix+"*.trak")); old != nil {
		for _, o := range old {
			if o != name {
				os.Remove(o)
			}
		}
	}
	return name, nil
}
