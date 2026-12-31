package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFinalPromotesTheNewestValidRun(t *testing.T) {
	runs, out := t.TempDir(), t.TempDir()
	write := func(dir, result string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(runs, dir), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(runs, dir, "result.json"), []byte(result), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("20260101T000000Z-X4", `{"paid":1,"problems":[]}`)
	write("20260102T000000Z-X4", `{"paid":2,"problems":[]}`)
	write("20260103T000000Z-X4", `{"paid":3,"problems":["invalid run: too slow"]}`)
	write("20260104T000000Z-X4", `{"paid":4,"problems":[],"dirty":true}`)
	write("20260102T000000Z-X3", `{"problems":["invalid run: too slow"]}`)
	write("20260102T000000Z-smoke", `{"problems":[]}`)
	if err := os.Mkdir(filepath.Join(runs, "20260105T000000Z-X4"), 0o750); err != nil { // interrupted
		t.Fatal(err)
	}

	readme := filepath.Join(out, "project.md")
	if err := os.WriteFile(readme, []byte("before\n"+tablesBegin+"old\n"+tablesEnd+"\nafter\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	said, err := Final(runs, out, readme)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Load(filepath.Join(out, "X4"))
	if err != nil || r.Paid != 2 {
		t.Errorf("X4 = %+v, %v; want the run of January 2", r, err)
	}
	raw, err := os.ReadFile(readme) // #nosec G304 -- a test file
	if err != nil {
		t.Fatal(err)
	}
	if text := string(raw); !strings.HasPrefix(text, "before\n") || !strings.HasSuffix(text, "\nafter\n") ||
		strings.Contains(text, "old\n") || !strings.Contains(text, "| X4 ") {
		t.Errorf("the readme was not updated:\n%s", text)
	}
	all := strings.Join(said, "\n")
	for _, want := range []string{"X4: promoted 20260102T000000Z-X4", "X3: no valid run", "headline.png: not drawn"} {
		if !strings.Contains(all, want) {
			t.Errorf("%q is missing in:\n%s", want, all)
		}
	}
	for _, name := range []string{"X3", "smoke"} {
		if _, err := os.Stat(filepath.Join(out, name)); err == nil {
			t.Errorf("%s was promoted", name)
		}
	}
}
