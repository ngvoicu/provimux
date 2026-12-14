package readings

import "time"

// releaseDateLayouts are the two forms providers.dev writes a release date in: a day, or a month where only the month
// is known.
var releaseDateLayouts = []string{time.DateOnly, "2006-01"}

// ReleaseDateOf is the release date the named refs state, as providers.dev writes it: a day (2006-01-02) or a month
// (2006-01), never a month padded to a day; "" where none states one. A ref's date is its reading's release_date, else
// the released of the offer that stands for it (entryOf). Of several refs the earliest date counts and a ref stating
// none is passed over: a date describes the model and constrains no request. A day is preferred to the month that
// holds it, being the more precise statement of the same release.
func (c *Catalog) ReleaseDateOf(refs []string) string {
	earliest := ""
	for _, ref := range refs {
		if date := c.releaseDateOfRef(ref); date != "" && (earliest == "" || releasedBefore(date, earliest)) {
			earliest = date
		}
	}
	return earliest
}

func (c *Catalog) releaseDateOfRef(ref string) string {
	reading, offer := c.entryOf(ref)
	if reading != nil {
		if date := releaseDate(reading.ReleaseDate); date != "" {
			return date
		}
	}
	if offer != nil {
		return releaseDate(offer.Released)
	}
	return ""
}

// releaseDate is value when it is a real day or month in providers.dev's form, else "".
func releaseDate(value *string) string {
	if value == nil {
		return ""
	}
	for _, layout := range releaseDateLayouts {
		if parsed, err := time.Parse(layout, *value); err == nil && parsed.Format(layout) == *value {
			return *value
		}
	}
	return ""
}

// releasedBefore orders two release dates by their month, then puts a day before the month that holds it, then the
// earlier day first. (A plain string order would put "2026-06" before "2026-06-15".)
func releasedBefore(left, right string) bool {
	const month = len("2006-01")
	if left[:month] != right[:month] {
		return left < right
	}
	if len(left) != len(right) {
		return len(left) > len(right)
	}
	return left < right
}
