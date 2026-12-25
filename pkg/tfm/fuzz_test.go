package tfm

import (
	"os"
	"path/filepath"
	"testing"
)

func FuzzParse(f *testing.F) {
	files, _ := filepath.Glob("testdata/*.txt")
	for _, name := range files {
		if b, err := os.ReadFile(name); err == nil {
			f.Add(string(b))
		}
	}
	f.Add("ATCSCC ADVZY 001 DCC 01/01/2027 ROUTE RQD\nNAME: X\nROUTES:\n\nORIG DEST ROUTE\n---- ---- -----\nKJFK KMIA >A B<\n")
	f.Fuzz(func(t *testing.T, text string) {
		_ = Looks(text)
		_, _ = ParseMIT(text)
		a, err := Parse(text)
		if err != nil {
			return
		}
		// What is read can be written, and what is written can be read.
		out, err := Build(a)
		if err != nil {
			return
		}
		if _, err := Parse(out); err != nil {
			t.Fatalf("the advisory was written as %q and that is not read: %v", out, err)
		}
	})
}
