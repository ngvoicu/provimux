package readings

import "testing"

func releaseDateTestReading(model string, date *string, offers ...Offer) Reading {
	r := valuesTestReading("p", model, nil, nil, nil, nil)
	r.ReleaseDate = date
	r.Offers = offers
	return r
}

func releaseDateTestOffer(id string, position int, linked bool, released string) Offer {
	offer := Offer{ID: id, Position: position, Released: &released}
	if linked {
		offer.Entry = &EntryLink{Provider: "p", Model: id}
	}
	return offer
}

func releaseDateText(value string) *string { return &value }

// A ref's date is its reading's release_date, else the released of the offer that stands for it (the reading's matching
// offer, or the listing's offer of that id where there is no reading); a day or a month as written, anything else none.
// Of several refs the earliest counts, a day before the month that holds it, and a ref stating none is passed over.
func TestCatalogReleaseDateOf(t *testing.T) {
	// date-safe: release dates are catalog values compared as text; nothing here reads the clock.
	cat, err := BuildCatalog(Snapshot{ContractVersion: 2, DatasetVersion: "ds-test", GeneratedAt: Instant("2026-01-02T00:00:00Z")}, ProviderReadings{
		Provider: "p",
		Listing:  &Listing{Basis: "live"},
		Readings: []Reading{
			releaseDateTestReading("day", releaseDateText("2026-06-15")),
			releaseDateTestReading("month", releaseDateText("2026-06")),
			releaseDateTestReading("earlier-month", releaseDateText("2026-05")),
			releaseDateTestReading("later-day", releaseDateText("2026-07-01")),
			releaseDateTestReading("undated", nil),
			releaseDateTestReading("offer-dated", nil, releaseDateTestOffer("offer-dated", 0, true, "2026-04-20")),
			releaseDateTestReading("both", releaseDateText("2026-06-12"), releaseDateTestOffer("both", 1, true, "2026-06")),
			releaseDateTestReading("bad-day", releaseDateText("2026-02-30"), releaseDateTestOffer("bad-day", 2, true, "2026-04")),
			releaseDateTestReading("junk", releaseDateText("June 2026")),
			releaseDateTestReading("short", releaseDateText("2026-6-1")),
			releaseDateTestReading("bad-month", releaseDateText("2026-13")),
			releaseDateTestReading("host", nil, releaseDateTestOffer("listed-only", 3, false, "2026-03-09")),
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
		{"the reading's offer when the reading states none", []string{"p/offer-dated"}, "2026-04-20"},
		{"the reading before its offer", []string{"p/both"}, "2026-06-12"},
		{"an impossible day falls to the offer", []string{"p/bad-day"}, "2026-04"},
		{"text that is no date", []string{"p/junk"}, ""},
		{"a day not in its written form", []string{"p/short"}, ""},
		{"an impossible month", []string{"p/bad-month"}, ""},
		{"no reading: the listing's offer", []string{"p/listed-only"}, "2026-03-09"},
		{"neither reading nor offer", []string{"p/missing", "q/day", "no-slash"}, ""},
		{"the earliest", []string{"p/later-day", "p/day"}, "2026-06-15"},
		{"a day before its month", []string{"p/month", "p/day"}, "2026-06-15"},
		{"a day before its month, either order", []string{"p/day", "p/month"}, "2026-06-15"},
		{"an earlier month before a later day", []string{"p/day", "p/earlier-month"}, "2026-05"},
		{"an earlier day before a later month", []string{"p/later-day", "p/month", "p/offer-dated"}, "2026-04-20"},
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
