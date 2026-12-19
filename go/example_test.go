package trak_test

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	trak "github.com/desx/trak/go"
)

const schema = `# A CI server.
root ci {
  name: list(str) = "ci",
  builds: list(build),
}

# One build.
object build {
  user: str,                   # who started it
  status: list(enum(running, ok, failed)) = running,
  log: text,
}
`

func Example() {
	dir, _ := os.MkdirTemp("", "trak")
	defer os.RemoveAll(dir)
	name := filepath.Join(dir, "ci.trak")
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)

	w, err := trak.OpenWriter(name, schema, &trak.Options{Now: func() time.Time { now = now.Add(time.Second); return now }})
	if err != nil {
		log.Fatal(err)
	}
	build, _ := w.Append("builds", map[string]any{"user": "ann", "log": "Compiling core...\nld: undefined symbol main"})
	w.Append(build.Path+".status", "failed")
	w.Remove(build.Path)

	then, _ := w.At(1) // right after the first append
	s1, _ := then.Text("builds.0.status")
	s2, _ := w.Latest().Text("builds.0.status")
	builds, _ := w.Latest().List("builds")
	fmt.Println(s1, s2, builds.Len(), builds.Count())
	w.Close()

	b, _ := os.ReadFile(name)
	fmt.Print(string(b))
	// Output:
	// running failed 0 1
	// trak 2.0
	// # A CI server.
	// root ci {
	//   name: list(str) = "ci",
	//   builds: list(build),
	// }
	//
	// # One build.
	// object build {
	//   user: str,                   # who started it
	//   status: list(enum(running, ok, failed)) = running,
	//   log: text,
	// }
	// ##[ schema ]##iNA
	// user: ann
	// --[ log ]--
	// Compiling core...
	// ld: undefined symbol main
	// --[ /log ]--
	// ==[ builds.0 1 20261113T090001.000Z ]==dBDbR
	// status: failed
	// ==[ builds.0.status.0 2 20261113T090002.000Z ]==PG
	// ==[ -builds.0 3 20261113T090003.000Z ]==A
}
