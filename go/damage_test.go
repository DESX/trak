package trak

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const countSchema = "root r {\n  a: list(num),\n  t: list(text),\n}\n"

// refused requires that no writer opens the file at name, that its bytes stay as
// they are, and that a reader says it is damaged.
func refused(t *testing.T, name string) {
	t.Helper()
	was, _ := os.ReadFile(name)
	start := time.Now()
	if w, err := OpenWriter(name, "", nil); err == nil {
		w.Close()
		t.Error("the writer took a damaged file")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("refusing it took %v", d)
	}
	if b, _ := os.ReadFile(name); !bytes.Equal(b, was) {
		t.Errorf("the writer cut %d bytes to %d", len(was), len(b))
	}
	f, err := Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Damage() == nil {
		t.Errorf("the reader shows version %d and says nothing is wrong", f.Version())
	}
}

// One byte changed in a record's line must not cost the good records after it.
func TestDamageKeepsLaterRecords(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1<<30)
	for i := 0; i < 3000; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	line := bytes.Index(whole, []byte("==[ a.100 101 "))
	last := bytes.LastIndex(whole, []byte("==[ "))
	for what, at := range map[string]int{
		"mark": line, "path": line + 4, "version": line + 11, "time": line + 16,
		"end": bytes.IndexByte(whole[line:], '\n') + line,
		// The last record's line: a whole line isn't torn.
		"last": last + bytes.IndexByte(whole[last:], ']'),
	} {
		t.Run(what, func(t *testing.T) {
			b := bytes.Clone(whole)
			b[at] = '~'
			os.WriteFile(name, b, 0o644)
			refused(t, name)
		})
	}
}

func TestDamagedIndexKeepsLaterRecords(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 400)
	for i := 0; i < 700; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	b, _ := os.ReadFile(name)
	b[bytes.LastIndex(b, []byte("##[ index"))+5] = '~'
	os.WriteFile(name, b, 0o644)
	refused(t, name)
}

// A schema after the damage counts too, with nothing after it.
func TestDamageBeforeSchema(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	app(t, w, "a", 1)
	app(t, w, "a", 2)
	w.Close()
	create(t, name, strings.Replace(countSchema, "  t:", "  b: list(str),\n  t:", 1), 1000).Close()
	b, _ := os.ReadFile(name)
	b[bytes.Index(b, []byte("==[ a.1 "))] = '~'
	os.WriteFile(name, b, 0o644)
	refused(t, name)
}

// A torn append whose text holds lines copied from the file is still torn.
func TestTornTextLikeRecords(t *testing.T) {
	name := temp(t)
	w := create(t, name, countSchema, 1000)
	for i := 0; i < 5; i++ {
		app(t, w, "a", i)
	}
	w.Close()
	whole, _ := os.ReadFile(name)
	i := bytes.Index(whole, []byte("a: 0\n"))
	torn := fmt.Sprintf("%s--[ t ]--\nthe file so far:\n%s==[ not a record\nand th", whole, whole[i:])
	os.WriteFile(name, []byte(torn), 0o644)
	f, err := Open(name)
	if err != nil || f.Damage() != nil || f.Version() != 5 {
		t.Fatal(err, f.Damage(), f.Version())
	}
	f.Close()
	w, err = OpenWriter(name, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if w.Close(); w.Size() != int64(len(whole)) {
		t.Fatalf("%d bytes, want %d", w.Size(), len(whole))
	}
}
