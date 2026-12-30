package readings

import "testing"

func releaseDateTestReading(model string, date *string) Reading {
	r := valuesTestReading("p", model, nil, nil, nil, nil)
	r.ReleaseDate = date
	return r
}

func releaseDateText(value string) *string { return &value }

// A ref's date is its reading's release_date (providers.dev folds a listing's released into it), a day or a month as
// written, anything else none. Of several refs the earliest counts, a day before the month that holds it, and a ref
// stating none is passed over.
func TestCatalogReleaseDateOf(t *testing.T) {
	// date-safe: release dates are catalog values compared as text; nothing here reads the clock.
	listed := releaseDateTestReading("listed-only", releaseDateText("2026-03-09"))
	listed.ListingOnly = true
	cat, err := BuildCatalog(Snapshot{ContractVersion: 3, DatasetVersion: "ds-test", GeneratedAt: Instant("2026-01-02T00:00:00Z")}, ProviderReadings{
		Provider: "p",
		Readings: []Reading{
			releaseDateTestReading("day", releaseDateText("2026-06-15")),
			releaseDateTestReading("month", releaseDateText("2026-06")),
			releaseDateTestReading("earlier-month", releaseDateText("2026-05")),
			releaseDateTestReading("later-day", releaseDateText("2026-07-01")),
			releaseDateTestReading("undated", nil),
			releaseDateTestReading("april-day", releaseDateText("2026-04-20")),
			releaseDateTestReading("bad-day", releaseDateText("2026-02-30")),
			releaseDateTestReading("junk", releaseDateText("June 2026")),
			releaseDateTestReading("short", releaseDateText("2026-6-1")),
			releaseDateTestReading("bad-month", releaseDateText("2026-13")),
			listed,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		refs []string
		want string
	}{
		{"a day", []string{"p/day"}, "2026-06-15"},
		{"a month stays a month", []string{"p/month"}, "2026-06"},
		{"no date", []string{"p/undated"}, ""},
		{"an impossible day", []string{"p/bad-day"}, ""},
		{"text that is no date", []string{"p/junk"}, ""},
		{"a day not in its written form", []string{"p/short"}, ""},
		{"an impossible month", []string{"p/bad-month"}, ""},
		{"a listing-only reading", []string{"p/listed-only"}, "2026-03-09"},
		{"no reading", []string{"p/missing", "q/day", "no-slash"}, ""},
		{"the earliest", []string{"p/later-day", "p/day"}, "2026-06-15"},
		{"a day before its month", []string{"p/month", "p/day"}, "2026-06-15"},
		{"a day before its month, either order", []string{"p/day", "p/month"}, "2026-06-15"},
		{"an earlier month before a later day", []string{"p/day", "p/earlier-month"}, "2026-05"},
		{"an earlier day before a later month", []string{"p/later-day", "p/month", "p/april-day"}, "2026-04-20"},
		{"refs stating none are passed over", []string{"p/undated", "p/missing", "p/day", ""}, "2026-06-15"},
		{"no refs", nil, ""},
	} {
		if got := cat.ReleaseDateOf(tc.refs); got != tc.want {
			t.Errorf("%s: ReleaseDateOf(%v) = %q, want %q", tc.name, tc.refs, got, tc.want)
		}
	}
	var none *Catalog
	if got := none.ReleaseDateOf([]string{"p/day"}); got != "" {
		t.Fatalf("a nil catalog states %q", got)
	}
}
