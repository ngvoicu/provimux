package cliproxy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The record keeps an answer's own entry and nothing beside it: the file names each entry once per row, and a file an
// earlier build wrote with a second name of the same answers ("contract1") reads as the entry alone, once, at its
// newest item.
func TestProvimuxAnsweredKeepsTheEntryOnce(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) // date-safe: a fixed clock
	dir := t.TempDir()
	b := newProvimuxAnsweredBook(func() time.Time { return now })
	b.setPlace(dir)
	b.note("k", "c", "m", "n", "devin/explicit-declaration")
	b.note("k", "c", "m", "n", "devin/explicit-declaration")
	b.flush()
	raw, err := os.ReadFile(filepath.Join(dir, provimuxAnsweredFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"contract1"`) || strings.Count(string(raw), `"devin/explicit-declaration"`) != 1 {
		t.Fatalf("the file: %s", raw)
	}

	// date-safe: fixed times of the earlier build's file, read at the fixed clock above
	earlier := `{"version":1,"rows":[{"credential":"c","marker":"m","name":"n","client":"k","items":[` +
		`{"entry":"devin/explicit-declaration","contract1":"devin/swe-2-1","at":"2030-01-02T03:00:00Z","seq":7},` +
		`{"entry":"devin/explicit-declaration","at":"2030-01-01T03:00:00Z","seq":3},` +
		`{"entry":null,"at":"2030-01-01T02:00:00Z","seq":2}]}]}`
	if err = os.WriteFile(filepath.Join(dir, provimuxAnsweredFile), []byte(earlier), 0o600); err != nil {
		t.Fatal(err)
	}
	again := newProvimuxAnsweredBook(func() time.Time { return now })
	again.setPlace(dir)
	items := again.read("k", false, "c", "m", "n")
	if len(items) != 2 || items[0].Entry != "devin/explicit-declaration" || !items[0].At.Equal(time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC)) || items[1].Entry != "" { // date-safe: the fixed values above
		t.Fatalf("an earlier file: %+v", items)
	}
}
