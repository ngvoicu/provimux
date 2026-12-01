package cliproxy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The record keeps contract 1's entry of an answer beside the answer's own where the two differ (a Devin id whose
// catalog model and listing row differ), writes it only then, and reads both back; a file without it (pmx.3's) reads
// as the same entry for both.
func TestProvimuxAnsweredKeepsContract1Entry(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) // date-safe: a fixed clock
	dir := t.TempDir()
	b := newProvimuxAnsweredBook(func() time.Time { return now })
	b.setPlace(dir)
	b.noteEntries("k", "c", "m", "n", "devin/explicit-declaration", "devin/swe-2-1")
	b.noteEntries("k", "c", "m", "n2", "openai/gpt-x", "openai/gpt-x")
	b.flush()
	raw, err := os.ReadFile(filepath.Join(dir, provimuxAnsweredFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), `"contract1"`) != 1 {
		t.Fatalf("contract1 written only where it differs: %s", raw)
	}
	again := newProvimuxAnsweredBook(func() time.Time { return now })
	again.setPlace(dir)
	for name, want := range map[string][2]string{"n": {"devin/explicit-declaration", "devin/swe-2-1"}, "n2": {"openai/gpt-x", "openai/gpt-x"}} {
		items := again.read("k", false, "c", "m", name)
		if len(items) != 1 || items[0].Entry != want[0] || items[0].Contract1Entry != want[1] {
			t.Fatalf("%s: %+v, want %v", name, items, want)
		}
	}
}
