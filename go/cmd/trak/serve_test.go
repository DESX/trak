package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/desx/trak/go/internal/convert"
)

// lockedBuffer is a bytes.Buffer safe to read while serve writes to it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func vector(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "conformance", "valid", "004-deep.trak"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func serveDir(t *testing.T) (string, []byte) {
	t.Helper()
	dir := t.TempDir()
	data := vector(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "a.trak"), data, 0o644))
	must(os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not trak"), 0o644))
	must(os.WriteFile(filepath.Join(dir, ".hidden.trak"), data, 0o644))
	must(os.MkdirAll(filepath.Join(dir, "sub", "deeper"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "sub", "b.trak"), data[:100], 0o644))
	outside := filepath.Join(t.TempDir(), "secret.trak")
	must(os.WriteFile(outside, []byte("secret"), 0o644))
	if runtime.GOOS != "windows" {
		must(os.Symlink(outside, filepath.Join(dir, "escape.trak")))
		must(os.Symlink(filepath.Join(dir, "a.trak"), filepath.Join(dir, "sub", "link.trak")))
	}
	return dir, data
}

func fetch(t *testing.T, h http.Handler, method, url string, header map[string]string) *http.Response {
	t.Helper()
	req := httptest.NewRequest(method, url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Result()
}

func TestServeListing(t *testing.T) {
	dir, data := serveDir(t)
	s, err := newServer(dir, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	res := fetch(t, s, "GET", "/viewer/api/files", nil)
	var l listing
	if err := json.NewDecoder(res.Body).Decode(&l); err != nil {
		t.Fatal(err)
	}
	if len(l.Dirs) != 1 || l.Dirs[0] != "sub" {
		t.Errorf("dirs = %v", l.Dirs)
	}
	if len(l.Files) != 1 || l.Files[0].Name != "a.trak" || l.Files[0].Size != int64(len(data)) {
		t.Errorf("files = %+v (hidden files, other files and escaping links are left out)", l.Files)
	}
	if real, _ := filepath.EvalSymlinks(dir); l.Root != real || l.Dir != real {
		t.Errorf("root = %q, dir = %q, want %q", l.Root, l.Dir, real)
	}
	if len(l.Files) == 1 && (l.Files[0].Desc == "" || l.Files[0].Error != "") {
		t.Errorf("a.trak: desc %q, error %q", l.Files[0].Desc, l.Files[0].Error)
	}
	for _, bad := range []string{"..", "../..", "/etc", "sub/../..", ".git", "sub/./deeper", "nope"} {
		if res := fetch(t, s, "GET", "/viewer/api/files?dir="+bad, nil); res.StatusCode != http.StatusNotFound {
			t.Errorf("dir=%q: status %d", bad, res.StatusCode)
		}
	}
}

func TestServeRead(t *testing.T) {
	dir, data := serveDir(t)
	s, _ := newServer(dir, t.TempDir())
	res := fetch(t, s, "GET", "/viewer/api/read?path=a.trak&r=0+9,20+5,0+0,100+10", nil)
	body, _ := io.ReadAll(res.Body)
	want := string(data[0:9]) + string(data[20:25]) + string(data[100:110])
	if res.StatusCode != 200 || string(body) != want {
		t.Errorf("read: %d %q, want %q", res.StatusCode, body, want)
	}
	if res.Header.Get("X-Trak-Size") != itoa(len(data)) || res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", res.Header)
	}
	if res := fetch(t, s, "GET", "/viewer/api/read?path=a.trak&r=", nil); res.StatusCode != 200 || res.Header.Get("X-Trak-Size") != itoa(len(data)) {
		t.Errorf("size only: %d", res.StatusCode)
	}
	big := strings.Repeat("0+1,", maxRanges) + "0+1"
	for q, code := range map[string]int{
		"path=a.trak&r=0+99999":       http.StatusRequestedRangeNotSatisfiable,
		"path=a.trak&r=-1+2":          http.StatusRequestedRangeNotSatisfiable,
		"path=a.trak&r=x":             http.StatusRequestedRangeNotSatisfiable,
		"path=a.trak&r=" + big:        http.StatusRequestEntityTooLarge,
		"path=notes.txt&r=0+1":        http.StatusNotFound,
		"path=../a.trak&r=0+1":        http.StatusNotFound,
		"path=.hidden.trak&r=0+1":     http.StatusNotFound,
		"path=escape.trak&r=0+1":      http.StatusNotFound,
		"path=sub%5Cb.trak&r=0+1":     http.StatusNotFound,
		"path=sub/../a.trak&r=0+1":    http.StatusNotFound,
		"path=sub/missing.trak&r=0+1": http.StatusNotFound,
	} {
		if q == "path=escape.trak&r=0+1" && runtime.GOOS == "windows" {
			continue
		}
		if res := fetch(t, s, "GET", "/viewer/api/read?"+q, nil); res.StatusCode != code {
			t.Errorf("%s: %d, want %d", q, res.StatusCode, code)
		}
	}
	if res := fetch(t, s, "POST", "/viewer/api/read?path=a.trak&r=0+1", nil); res.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", res.StatusCode)
	}
}

func TestServeFiles(t *testing.T) {
	dir, data := serveDir(t)
	s, _ := newServer(dir, t.TempDir())
	res := fetch(t, s, "GET", "/viewer/files/a.trak", map[string]string{"Range": "bytes=0-8"})
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusPartialContent || string(body) != "trak 2.0\n" {
		t.Errorf("range: %d %q", res.StatusCode, body)
	}
	res = fetch(t, s, "GET", "/viewer/files/sub/b.trak", nil)
	body, _ = io.ReadAll(res.Body)
	if !bytes.Equal(body, data[:100]) {
		t.Error("sub/b.trak")
	}
	for _, p := range []string{"notes.txt", ".hidden.trak", "../a.trak", "sub", "escape.trak", "missing.trak"} {
		if res := fetch(t, s, "GET", "/viewer/files/"+p, nil); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d", p, res.StatusCode)
		}
	}
}

func TestServeViewerAndPrefix(t *testing.T) {
	dir, _ := serveDir(t)
	stop := make(chan struct{})
	var out lockedBuffer
	done := make(chan error, 1)
	go func() {
		done <- serve(&out, args{pos: []string{dir}, flags: map[string]string{"addr": "127.0.0.1:0", "prefix": "/trak/", "cache": t.TempDir()}}, stop)
	}()
	var base string
	for i := 0; i < 100 && base == ""; i++ {
		time.Sleep(20 * time.Millisecond)
		if s := out.String(); strings.Contains(s, "http://") {
			base = strings.TrimSpace(s[strings.Index(s, "http://"):])
		}
	}
	if !strings.HasSuffix(base, "/trak/") {
		t.Fatalf("serve printed %q", out.String())
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Get(base)
	if err != nil || res.StatusCode != http.StatusFound || res.Header.Get("Location") != "viewer/" {
		t.Fatalf("/trak/: %v %v", err, res)
	}
	for path, kind := range map[string]string{"viewer/": "text/html", "viewer/app.js": "javascript", "js/src/index.js": "javascript", "viewer/style.css": "text/css"} {
		res, err := http.Get(base + path)
		if err != nil || res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), kind) {
			t.Errorf("%s: %v %v", path, err, res.Header.Get("Content-Type"))
			continue
		}
		if !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'self'") {
			t.Errorf("%s: no CSP", path)
		}
	}
	if res, _ := http.Get(base + "viewer/api/read?path=a.trak&r=0+4"); res.StatusCode != 200 {
		t.Errorf("read under prefix: %d", res.StatusCode)
	}
	close(stop)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestEmbeddedUIIsFresh(t *testing.T) {
	for _, dir := range []string{"viewer", "js/src"} {
		src := filepath.Join("..", "..", "..", dir)
		ents, err := os.ReadDir(src)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".js") && !strings.HasSuffix(e.Name(), ".html") && !strings.HasSuffix(e.Name(), ".css") {
				continue
			}
			a, _ := os.ReadFile(filepath.Join(src, e.Name()))
			b, err := uiFiles.ReadFile("ui/" + dir + "/" + e.Name())
			if err != nil || !bytes.Equal(a, b) {
				t.Errorf("ui/%s/%s is stale: run go generate ./cmd/trak", dir, e.Name())
			}
		}
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// A trak 1.2 file is served as a 2.0 copy, once it is converted.
func TestServeOld(t *testing.T) {
	dir := t.TempDir()
	old, err := os.ReadFile(filepath.Join("..", "..", "internal", "convert", "testdata", "001-ci.trak"))
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "old.trak")
	if err := os.WriteFile(src, old, 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := newServer(dir, t.TempDir())
	defer s.old.busy.Wait()
	wait := func() []byte {
		t.Helper()
		for i := 0; i < 500; i++ {
			res := fetch(t, s, "GET", "/viewer/files/old.trak", nil)
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode == 200 {
				return body
			}
			if res.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "1.2") {
				t.Fatalf("status %d: %s", res.StatusCode, body)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("never converted")
		return nil
	}
	first := wait()
	if !bytes.HasPrefix(first, []byte("trak 2.")) {
		t.Fatalf("served %.20q", first)
	}
	res := fetch(t, s, "GET", "/viewer/api/files", nil)
	var l listing
	if err := json.NewDecoder(res.Body).Decode(&l); err != nil || len(l.Files) != 1 || l.Files[0].Error != "" {
		t.Errorf("listing %+v, %v", l.Files, err)
	}
	if got := fetch(t, s, "GET", "/viewer/api/read?path=old.trak&r=0+5", nil); got.Header.Get("X-Trak-Size") != itoa(len(first)) {
		t.Errorf("read: size %s, want the copy's %d", got.Header.Get("X-Trak-Size"), len(first))
	}
	// The file changes: until the new copy is ready the old one is served.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(src, later, later); err != nil {
		t.Fatal(err)
	}
	if body := wait(); !bytes.Equal(body, first) {
		t.Errorf("the copy of the same content differs")
	}
	s.old.busy.Wait()
	if copies, _ := filepath.Glob(filepath.Join(s.old.dir, "*")); len(copies) != 1 {
		t.Errorf("cache holds %v, want only the newest copy", copies)
	}
}

// A damaged file says so: a 1.2 one can't be shown, and a 2.0 one is listed as damaged.
func TestServeDamaged(t *testing.T) {
	dir := t.TempDir()
	old, err := os.ReadFile(filepath.Join("..", "..", "internal", "convert", "testdata", "001-ci.trak"))
	if err != nil {
		t.Fatal(err)
	}
	first := bytes.Index(old, []byte("\n==[ ")) + 1
	old[first] = '~' // the first append's line
	if err := os.WriteFile(filepath.Join(dir, "old.trak"), old, 0o644); err != nil {
		t.Fatal(err)
	}
	cur := vector(t)
	last := bytes.LastIndex(cur, []byte("\n==[ ")) + 1
	cur[last+bytes.IndexByte(cur[last:], ']')] = '~' // the last append's line, which is whole
	if err := os.WriteFile(filepath.Join(dir, "new.trak"), cur, 0o644); err != nil {
		t.Fatal(err)
	}
	s, _ := newServer(dir, t.TempDir())
	defer s.old.busy.Wait()
	var res *http.Response
	for i := 0; i < 500; i++ {
		if res = fetch(t, s, "GET", "/viewer/api/read?path=old.trak&r=", nil); res.StatusCode != http.StatusServiceUnavailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "damaged") {
		t.Errorf("a damaged 1.2 file: %d %s", res.StatusCode, body)
	}
	var l listing
	if err := json.NewDecoder(fetch(t, s, "GET", "/viewer/api/files", nil).Body).Decode(&l); err != nil || len(l.Files) != 2 {
		t.Fatalf("listing %+v, %v", l.Files, err)
	}
	for _, f := range l.Files {
		if !strings.Contains(f.Error, "damaged") {
			t.Errorf("%s is listed with desc %q, error %q", f.Name, f.Desc, f.Error)
		}
	}
}

// A conversion that fails for a reason outside the file, here a cache it can't
// write to, is tried again; one the file makes fail is not.
func TestServeOldRetry(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs a folder this user can't write to")
	}
	dir := t.TempDir()
	old, err := os.ReadFile(filepath.Join("..", "..", "internal", "convert", "testdata", "001-ci.trak"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "old.trak"), old, 0o644)
	cache := filepath.Join(t.TempDir(), "cache")
	os.Mkdir(cache, 0o500)
	s, _ := newServer(dir, cache)
	s.old.retry = time.Hour
	defer s.old.busy.Wait()
	status := func() (int, string) {
		t.Helper()
		for i := 0; i < 500; i++ {
			res := fetch(t, s, "GET", "/viewer/api/read?path=old.trak&r=", nil)
			body, _ := io.ReadAll(res.Body)
			if res.StatusCode != http.StatusServiceUnavailable || strings.Contains(string(body), "failed for now") {
				return res.StatusCode, string(body)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no answer")
		return 0, ""
	}
	if code, body := status(); code != http.StatusServiceUnavailable {
		t.Errorf("with a cache it can't write to: %d %s", code, body)
	}
	os.Chmod(cache, 0o700)
	s.old.mu.Lock()
	for _, j := range s.old.jobs {
		j.again = time.Now() // as if the hour had passed
	}
	s.old.mu.Unlock()
	if code, body := status(); code != 200 {
		t.Errorf("once it can: %d %s", code, body)
	}
	s.old.busy.Wait()
	copies, _ := filepath.Glob(filepath.Join(cache, "*"))
	if len(copies) != 1 || !strings.Contains(filepath.Base(copies[0]), fmt.Sprintf("-v%d-", convert.Version)) {
		t.Errorf("the cache holds %v: one copy, named with the converter's version", copies)
	}
}

// Two servers sharing a cache each make their copy apart, and both serve it whole.
func TestServeOldShared(t *testing.T) {
	dir := t.TempDir()
	old, err := os.ReadFile(filepath.Join("..", "..", "internal", "convert", "testdata", "001-ci.trak"))
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "old.trak"), old, 0o644)
	cache := t.TempDir()
	var bodies [2][]byte
	var wg sync.WaitGroup
	for i := range bodies {
		s, _ := newServer(dir, cache)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer s.old.busy.Wait()
			for k := 0; k < 500; k++ {
				res := fetch(t, s, "GET", "/viewer/files/old.trak", nil)
				if res.StatusCode == 200 {
					bodies[i], _ = io.ReadAll(res.Body)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
	}
	wg.Wait()
	if !bytes.HasPrefix(bodies[0], []byte("trak 2.")) || !bytes.Equal(bodies[0], bodies[1]) {
		t.Errorf("the servers sent %d and %d bytes", len(bodies[0]), len(bodies[1]))
	}
	if left, _ := filepath.Glob(filepath.Join(cache, "*.part-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func oldVector(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "internal", "convert", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// waitServed asks for a file until it is served, and returns its status then.
func waitServed(t *testing.T, s *server, path string) int {
	t.Helper()
	for i := 0; i < 1000; i++ {
		res := fetch(t, s, "GET", "/viewer/files/"+path, nil)
		if res.StatusCode != http.StatusServiceUnavailable {
			return res.StatusCode
		}
		time.Sleep(5 * time.Millisecond)
	}
	return http.StatusServiceUnavailable
}

// onlyCopy returns the copy of the one 1.2 file the server converted. Its jobs are
// by the file's path with links resolved, which isn't the test's on every system.
// Callers hold no lock.
func onlyCopy(t *testing.T, s *server) string {
	t.Helper()
	s.old.mu.Lock()
	defer s.old.mu.Unlock()
	if len(s.old.jobs) != 1 {
		t.Fatalf("%d jobs", len(s.old.jobs))
	}
	for _, j := range s.old.jobs {
		return j.done
	}
	return ""
}

// A server sharing the cache that finishes an older copy leaves a newer one alone,
// and a server whose copy was deleted makes it again.
func TestServeOldSharedNewer(t *testing.T) {
	dir, cache := t.TempDir(), t.TempDir()
	src := filepath.Join(dir, "old.trak")
	os.WriteFile(src, oldVector(t, "001-ci.trak"), 0o644)
	t1, t2 := time.Now().Add(-time.Hour), time.Now()
	os.Chtimes(src, t2, t2)
	b, _ := newServer(dir, cache)
	defer b.old.busy.Wait()
	if code := waitServed(t, b, "old.trak"); code != 200 {
		t.Fatalf("b: %d", code)
	}
	b.old.busy.Wait()
	// a sees the file as it was before, and makes that copy late.
	os.Chtimes(src, t1, t1)
	a, _ := newServer(dir, cache)
	defer a.old.busy.Wait()
	if code := waitServed(t, a, "old.trak"); code != 200 {
		t.Fatalf("a: %d", code)
	}
	a.old.busy.Wait()
	newer := onlyCopy(t, b)
	if _, err := os.Stat(newer); err != nil {
		t.Errorf("a deleted b's newer copy: %v", err)
	}
	// Someone deletes b's copy: b makes it again rather than wait for ever.
	os.Chtimes(src, t2, t2)
	os.Remove(newer)
	if code := waitServed(t, b, "old.trak"); code != 200 {
		t.Errorf("b, after its copy was deleted: %d", code)
	}
}

// What a conversion that never finished left is removed while the server runs; a
// folder another server is still writing to is not.
func TestServeOldLeftovers(t *testing.T) {
	dir, cache := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(dir, "old.trak"), oldVector(t, "001-ci.trak"), 0o644)
	long := time.Now().Add(-time.Hour)
	dead := filepath.Join(cache, "x.trak.part-1")
	os.Mkdir(dead, 0o700)
	os.WriteFile(filepath.Join(dead, "copy.trak"), []byte("trak 2.0\n"), 0o644)
	os.Chtimes(filepath.Join(dead, "copy.trak"), long, long)
	os.Chtimes(dead, long, long)
	earlier := filepath.Join(cache, "y-1-2.trak.part") // as an earlier server named them
	os.WriteFile(earlier, []byte("trak 2.0\n"), 0o644)
	os.Chtimes(earlier, long, long)
	live := filepath.Join(cache, "z.trak.part-2")
	os.Mkdir(live, 0o700)
	os.WriteFile(filepath.Join(live, "copy.trak"), []byte("trak 2.0\n"), 0o644)
	s, _ := newServer(dir, cache)
	defer s.old.busy.Wait()
	// Made after the server started, as a crash while it runs leaves them.
	os.Mkdir(dead+"b", 0o700)
	os.Chtimes(dead+"b", long, long)
	if code := waitServed(t, s, "old.trak"); code != 200 {
		t.Fatal(code)
	}
	s.old.busy.Wait()
	for _, p := range []string{dead, earlier, dead + "b"} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is left", filepath.Base(p))
		}
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("the live folder was removed: %v", err)
	}
	// A file that is gone: its copy goes at the next conversion.
	copy := onlyCopy(t, s)
	os.WriteFile(filepath.Join(dir, "other.trak"), oldVector(t, "004-nested.trak"), 0o644)
	os.Remove(filepath.Join(dir, "old.trak"))
	if code := waitServed(t, s, "other.trak"); code != 200 {
		t.Fatal(code)
	}
	s.old.busy.Wait()
	if _, err := os.Stat(copy); err == nil {
		t.Error("the copy of a file that is gone is kept")
	}
}

// The listing keeps a description only for the file as it is, and no error that can
// pass: a file this user couldn't read, a 1.2 file replaced while its copy was made.
func TestServeListingCache(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.trak"), vector(t), 0o644)
	os.WriteFile(filepath.Join(dir, "old.trak"), oldVector(t, "001-ci.trak"), 0o644)
	s, _ := newServer(dir, t.TempDir())
	defer s.old.busy.Wait()
	list := func() map[string]fileEntry {
		t.Helper()
		var l listing
		if err := json.NewDecoder(fetch(t, s, "GET", "/viewer/api/files", nil).Body).Decode(&l); err != nil {
			t.Fatal(err)
		}
		out := map[string]fileEntry{}
		for _, f := range l.Files {
			out[f.Name] = f
		}
		return out
	}
	if runtime.GOOS != "windows" && os.Getuid() != 0 {
		os.Chmod(filepath.Join(dir, "a.trak"), 0)
		if e := list()["a.trak"]; e.Error == "" {
			t.Errorf("a file it can't read: %+v", e)
		}
		os.Chmod(filepath.Join(dir, "a.trak"), 0o644)
		if e := list()["a.trak"]; e.Error != "" || e.Desc == "" {
			t.Errorf("once it can: %+v", e)
		}
	}
	waitServed(t, s, "old.trak")
	s.old.busy.Wait()
	first := list()["old.trak"].Desc
	// The file is replaced by another: until its copy is made, the old one is served.
	os.WriteFile(filepath.Join(dir, "old.trak"), oldVector(t, "004-nested.trak"), 0o644)
	later := time.Now().Add(time.Hour)
	os.Chtimes(filepath.Join(dir, "old.trak"), later, later)
	list()
	s.old.busy.Wait()
	if got := list()["old.trak"].Desc; got == first || got == "" {
		t.Errorf("the replaced file is still described as %q", got)
	}
}

// While a 1.2 file's copy is made again and again, a request always gets a copy: the
// old one is not deleted between the moment it is picked and the moment it is opened.
func TestServeOldOpenWhileReplaced(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "old.trak")
	os.WriteFile(src, oldVector(t, "001-ci.trak"), 0o644)
	s, _ := newServer(dir, t.TempDir())
	defer s.old.busy.Wait()
	waitServed(t, s, "old.trak")
	s.old.opening = func() { time.Sleep(time.Millisecond) } // a wider window for a deletion
	stop := time.Now().Add(2 * time.Second)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(stop) {
				res := fetch(t, s, "GET", "/viewer/api/read?path=old.trak&r=0+5", nil)
				if c := res.StatusCode; c != 200 {
					body, _ := io.ReadAll(res.Body)
					t.Errorf("status %d: %s", c, body)
					return
				}
			}
		}()
	}
	for i := 1; time.Now().Before(stop); i++ {
		at := time.Now().Add(time.Duration(i) * time.Minute)
		os.Chtimes(src, at, at)
		time.Sleep(20 * time.Millisecond) // a conversion takes a few ms
	}
	wg.Wait()
}

// A conversion that reads for longer than the idle time before it writes keeps its
// folder: no clean removes it meanwhile.
func TestServeOldLongRead(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "old.trak"), oldVector(t, "001-ci.trak"), 0o644)
	s, _ := newServer(dir, t.TempDir())
	defer s.old.busy.Wait()
	s.old.idle = 50 * time.Millisecond
	done := make(chan struct{})
	s.old.reading = func() {
		for range 20 { // another server's clean, while this one reads
			time.Sleep(15 * time.Millisecond)
			s.old.clean()
		}
		close(done)
	}
	fetch(t, s, "GET", "/viewer/files/old.trak", nil)
	<-done
	if code := waitServed(t, s, "old.trak"); code != 200 {
		t.Errorf("the conversion's folder was removed while it read: %d", code)
	}
}

// Two servers on one cache, after the file changed: when one deletes the other's
// copy, the other serves the copy already made, without converting again.
func TestServeOldSharedAfterChange(t *testing.T) {
	dir, cache := t.TempDir(), t.TempDir()
	src := filepath.Join(dir, "old.trak")
	os.WriteFile(src, oldVector(t, "001-ci.trak"), 0o644)
	a, _ := newServer(dir, cache)
	b, _ := newServer(dir, cache)
	defer a.old.busy.Wait()
	defer b.old.busy.Wait()
	for _, s := range []*server{a, b} {
		if code := waitServed(t, s, "old.trak"); code != 200 {
			t.Fatal(code)
		}
		s.old.busy.Wait()
	}
	later := time.Now().Add(time.Hour)
	os.Chtimes(src, later, later)
	if code := waitServed(t, a, "old.trak"); code != 200 { // a makes the new copy, and deletes the old one
		t.Fatal(code)
	}
	a.old.busy.Wait()
	ran := false
	b.old.reading = func() { ran = true }
	if res := fetch(t, b, "GET", "/viewer/files/old.trak", nil); res.StatusCode != 200 {
		t.Errorf("b answers %d", res.StatusCode)
	}
	b.old.busy.Wait()
	if ran {
		t.Error("b converted the file again")
	}
}

// A link to a sibling directory whose name starts with the root's leaves the root
// (mutation audit, s3).
func TestServeLinkToASiblingWithTheSamePrefix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	parent := t.TempDir()
	root, sibling := filepath.Join(parent, "data"), filepath.Join(parent, "data2")
	for _, d := range []string{root, sibling} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(sibling, "secret.trak"), vector(t), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(sibling, "secret.trak"), filepath.Join(root, "peek.trak")); err != nil {
		t.Fatal(err)
	}
	s, err := newServer(root, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"/viewer/api/read?path=peek.trak&r=0+9", "/viewer/files/peek.trak"} {
		if res := fetch(t, s, "GET", u, nil); res.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d", u, res.StatusCode)
		}
	}
}
