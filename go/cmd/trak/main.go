// Command trak inspects and serves trak files.
//
//	trak check FILE                 validate every append
//	trak stat FILE                  sizes, and bytes per thousand appends
//	trak schema FILE                print the schema
//	trak get FILE PATH [--at V]     print a value, a list's count or an object's fields,
//	                                now, at a version or at a time
//	trak search FILE TEXT [--under PATH] [--max N]   find text in values, newest first
//	trak convert OLD NEW            rewrite a trak 1.2 file as 2.0
//	trak serve DIR [--addr A] [--prefix /p] [--cache D]   the browser viewer; 1.2 files
//	                                are shown through 2.0 copies kept in D
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	trak "github.com/desx/trak/go"
	"github.com/desx/trak/go/internal/convert"
)

var errUsage = errors.New("usage")

const usage = `usage:
  trak check FILE
  trak stat FILE
  trak schema FILE
  trak get FILE PATH [--at VERSION or TIME]
  trak search FILE TEXT [--under PATH] [--max 100]
  trak convert OLD NEW
  trak serve DIR [--addr 127.0.0.1:8765] [--prefix /path] [--cache DIR]`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type args struct {
	pos   []string
	flags map[string]string
}

func parseArgs(in []string) (args, error) {
	a := args{flags: map[string]string{}}
	for i := 0; i < len(in); i++ {
		if s := in[i]; strings.HasPrefix(s, "--") {
			name, val, ok := strings.Cut(s[2:], "=")
			if !ok {
				if i+1 >= len(in) {
					return a, fmt.Errorf("%w: --%s needs a value", errUsage, name)
				}
				i++
				val = in[i]
			}
			a.flags[name] = val
		} else {
			a.pos = append(a.pos, s)
		}
	}
	return a, nil
}

func run(argv []string, out, errOut io.Writer) int {
	if len(argv) == 0 {
		fmt.Fprintln(errOut, usage)
		return 2
	}
	a, err := parseArgs(argv[1:])
	if err == nil {
		switch argv[0] {
		case "check":
			err = need(a, 1, func() error { return check(out, a.pos[0]) })
		case "stat":
			err = need(a, 1, func() error { return stat(out, a.pos[0]) })
		case "schema":
			err = need(a, 1, func() error { return printSchema(out, a.pos[0]) })
		case "get":
			err = need(a, 2, func() error { return get(out, a) })
		case "search":
			err = need(a, 2, func() error { return search(out, a) })
		case "convert":
			err = need(a, 2, func() error { return convertFile(out, a.pos[0], a.pos[1]) })
		case "serve":
			err = need(a, 1, func() error { return serve(out, a, nil) })
		default:
			err = fmt.Errorf("%w: unknown command %q", errUsage, argv[0])
		}
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintf(errOut, "trak: %v\n%s\n", err, usage)
		return 2
	}
	fmt.Fprintln(errOut, "trak:", err)
	return 1
}

func need(a args, n int, fn func() error) error {
	if len(a.pos) != n {
		return fmt.Errorf("%w: expected %d arguments", errUsage, n)
	}
	return fn()
}

func check(out io.Writer, name string) error {
	start := time.Now()
	rep, err := trak.CheckReport(name, &trak.CheckOptions{Progress: func(done, total uint64) {
		fmt.Fprintf(os.Stderr, "\r%d / %d versions", done, total)
	}})
	if rep != nil && rep.Versions >= 65536 {
		fmt.Fprintln(os.Stderr)
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: ok, %d versions, %d bytes, checked in %.1fs\n", name, rep.Versions, rep.Size, time.Since(start).Seconds())
	return nil
}

func stat(out io.Writer, name string) error {
	rep, err := trak.CheckReport(name, nil)
	if rep == nil {
		return err
	}
	mean, p99, max := rep.FooterStats()
	share := func(n int64) float64 { return 100 * float64(n) / float64(rep.Size) }
	per := func(n int64) float64 { return 1000 * float64(n) / float64(maxOf(rep.Versions, 1)) }
	fmt.Fprintf(out, "versions      %d\n", rep.Versions)
	fmt.Fprintf(out, "size          %d\n", rep.Size)
	fmt.Fprintf(out, "schema        %d\n", rep.SchemaBytes)
	fmt.Fprintf(out, "bodies        %d (%.1f%%), %.0f per 1000 appends\n", rep.BodyBytes, share(rep.BodyBytes), per(rep.BodyBytes))
	fmt.Fprintf(out, "footers       %d (%.1f%%), %.0f per 1000 appends\n", rep.FooterBytes, share(rep.FooterBytes), per(rep.FooterBytes))
	fmt.Fprintf(out, "footer bytes  mean %.0f, p99 %d, max %d\n", mean, p99, max)
	fmt.Fprintf(out, "index         %d (%.1f%%), %.0f per 1000 appends, in %d lines\n", rep.IndexBytes, share(rep.IndexBytes), per(rep.IndexBytes), rep.Indexes)
	return err
}

func maxOf(a, b uint64) uint64 {
	if a > b {
		return a
	}
	return b
}

func convertFile(out io.Writer, old, name string) error {
	res, err := convert.File(old, name)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "%s: %d appends\n", name, res.Appends)
	if res.Torn > 0 {
		fmt.Fprintf(out, "%s ends in an unfinished append: its %d bytes were left out\n", old, res.Torn)
	}
	return nil
}

// open opens a file to read, and warns if it is damaged: what is read then ends
// before the damage.
func open(name string) (*trak.File, error) {
	f, err := trak.Open(name)
	if err != nil {
		return nil, err
	}
	if derr := f.Damage(); derr != nil {
		fmt.Fprintf(os.Stderr, "trak: warning: %s is read only up to version %d: %v\n", name, f.Version(), derr)
	}
	return f, nil
}

func search(out io.Writer, a args) error {
	f, err := open(a.pos[0])
	if err != nil {
		return err
	}
	defer f.Close()
	left := 100
	if s, ok := a.flags["max"]; ok {
		if left, err = strconv.Atoi(s); err != nil || left < 1 {
			return fmt.Errorf("%w: bad --max %q", errUsage, s)
		}
	}
	return f.Search(context.Background(), trak.Query{Text: a.pos[1], Fold: true, Under: a.flags["under"]}, func(h trak.Hit) bool {
		fmt.Fprintf(out, "%s: %s\n", h.Leaf, strings.Join(strings.Fields(h.Context), " "))
		left--
		return left > 0
	})
}

func printSchema(out io.Writer, name string) error {
	f, err := open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.WriteString(out, f.Schema().Text)
	return err
}

func get(out io.Writer, a args) error {
	f, err := open(a.pos[0])
	if err != nil {
		return err
	}
	defer f.Close()
	v := f.Latest()
	if s, ok := a.flags["at"]; ok {
		if v, err = viewAt(f, s); err != nil {
			return err
		}
	}
	path := a.pos[1]
	if path == "." {
		path = ""
	}
	x, err := v.Get(path)
	if err != nil {
		return err
	}
	switch x := x.(type) {
	case trak.Leaf:
		if !x.Present {
			return fmt.Errorf("%s is absent", x.Path)
		}
		b, err := x.Bytes()
		if err != nil {
			return err
		}
		out.Write(b)
		if len(b) == 0 || b[len(b)-1] != '\n' {
			fmt.Fprintln(out)
		}
	case *trak.List:
		printList(out, x)
	case *trak.Object:
		return printObject(out, x)
	}
	return nil
}

// viewAt reads a version number or a time.
func viewAt(f *trak.File, s string) (*trak.View, error) {
	if n, err := strconv.ParseUint(s, 10, 64); err == nil {
		return f.At(n)
	}
	for _, layout := range []string{trak.TimestampLayout, time.RFC3339, "2006-01-02 15:04:05", "2006-01-02 15:04", "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, s, time.Local); err == nil {
			return f.AsOf(t)
		}
	}
	return nil, fmt.Errorf("%w: bad version or time %q", errUsage, s)
}

func printList(out io.Writer, l *trak.List) {
	fmt.Fprintf(out, "%s: %d items", l.Path(), l.Len())
	if n := l.Count() - l.Len(); n > 0 {
		fmt.Fprintf(out, ", %d removed", n)
	}
	fmt.Fprintln(out)
}

func printObject(out io.Writer, o *trak.Object) error {
	leaves, err := o.Leaves()
	if err != nil {
		return err
	}
	for _, l := range leaves {
		if !l.Present {
			continue
		}
		b, err := l.Bytes()
		if err != nil {
			return err
		}
		s := string(b)
		if len(s) > 100 || strings.Contains(s, "\n") {
			first, _, _ := strings.Cut(s, "\n")
			if len(first) > 80 {
				first = first[:80]
			}
			s = fmt.Sprintf("%s… (%d bytes)", first, len(b))
		}
		fmt.Fprintf(out, "%s: %s\n", l.Path, s)
	}
	for _, ref := range o.Type().Lists() {
		l, err := o.List(ref.Rel)
		if err != nil {
			return err
		}
		printList(out, l)
	}
	return nil
}
