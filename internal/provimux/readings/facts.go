package readings

import (
	"iter"
	"slices"
	"strings"
	"time"
)

const maxSafeInteger = 1<<53 - 1

type factKey uint8

const (
	billingModeKey factKey = iota + 1
	apiKey
	serviceTierKey
	regionKey
	cacheHintKey
	requestOptionKey
	batchKey
	inputKey
	atKey
)

var requestOptions = [...]string{"caching:auto", "caching:other", "cache:explicit", "cache:implicit"}

func (f Equalities) strings() [6]*string {
	return [6]*string{f.BillingMode, f.API, f.ServiceTier, f.Region, f.CacheHint, f.RequestOption}
}

func (f *Equalities) stringFields() [6]**string {
	return [6]**string{&f.BillingMode, &f.API, &f.ServiceTier, &f.Region, &f.CacheHint, &f.RequestOption}
}

func (f Facts) normalized() Facts {
	for _, field := range f.stringFields() {
		if *field != nil && **field == "" {
			*field = nil
		}
	}
	if f.RequestOption != nil && !slices.Contains(requestOptions[:], *f.RequestOption) {
		f.RequestOption = nil
	}
	if f.InputTokens != nil && (*f.InputTokens < 0 || *f.InputTokens > maxSafeInteger) {
		f.InputTokens = nil
	}
	if f.At != nil {
		if _, ok := f.At.calendar(); !ok {
			f.At = nil
		}
	}
	return f
}

func (f Facts) coveredBy(generatedAt Instant) bool {
	_, valid := generatedAt.calendar()
	return valid && f.At != nil && f.At.key() >= generatedAt.key()
}

func (i Instant) calendar() (time.Time, bool) {
	s := string(i)
	if len(s) < 20 || s[len(s)-1] != 'Z' {
		return time.Time{}, false
	}
	if len(s) > 20 {
		if s[19] != '.' || len(s) == 21 {
			return time.Time{}, false
		}
		for _, digit := range s[20 : len(s)-1] {
			if digit < '0' || digit > '9' {
				return time.Time{}, false
			}
		}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	// Parsing a calendar value may truncate fractions. Keep the original text
	// for comparisons and require the canonical whole-second UTC spelling.
	return t, err == nil && t.Format("2006-01-02T15:04:05") == s[:19]
}

func (i Instant) key() string {
	whole, fraction, _ := strings.Cut(strings.TrimSuffix(string(i), "Z"), ".")
	return whole + "." + strings.TrimRight(fraction, "0")
}

func representatives(key factKey, facts Facts, n int, when func(int) When) iter.Seq[Facts] {
	return func(yield func(Facts) bool) {
		switch key {
		case batchKey:
			facts.Batch = new(false)
			if yield(facts) {
				facts.Batch = new(true)
				yield(facts)
			}
		case inputKey:
			facts.InputTokens = new(int64(0))
			if !yield(facts) {
				return
			}
			seen := map[int64]bool{}
			for i := range n {
				if size := when(i).ContextTokensGT; size != nil && *size < maxSafeInteger && !seen[*size] {
					seen[*size] = true
					facts.InputTokens = new(*size + 1)
					if !yield(facts) {
						return
					}
				}
			}
		case atKey:
			for at := range timeRepresentatives(n, when) {
				facts.At = &at
				if !yield(facts) {
					return
				}
			}
		default:
			field := facts.stringFields()[key-1]
			if key == requestOptionKey {
				for _, value := range requestOptions {
					*field = &value
					if !yield(facts) {
						return
					}
				}
				return
			}
			seen := map[string]bool{}
			for i := range n {
				if value := when(i).strings()[key-1]; value != nil && !seen[*value] {
					seen[*value] = true
					*field = value
					if !yield(facts) {
						return
					}
				}
			}
			other := "_"
			for seen[other] {
				other += "_"
			}
			*field = &other
			yield(facts)
		}
	}
}

func timeRepresentatives(n int, when func(int) When) iter.Seq[Instant] {
	return func(yield func(Instant) bool) {
		days := []time.Time{time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}
		minutes := []int{0}
		for i := range n {
			w := when(i)
			if r := w.DateRange; r != nil {
				for _, boundary := range []*string{r.From, r.Until} {
					if boundary != nil {
						day, err := time.Parse(time.DateOnly, *boundary)
						if err == nil {
							days = append(days, day)
						}
					}
				}
			}
			if window := w.UTCWindow; window != nil {
				minutes = append(minutes, window.Start)
				if window.End < 1440 {
					minutes = append(minutes, window.End)
				}
			}
		}
		slices.Sort(minutes)
		minutes = slices.Compact(minutes)
		slices.SortFunc(days, time.Time.Compare)
		days = slices.Compact(days)
		for i := 0; i+1 < len(days); i++ {
			day := days[i]
			for weekday := 0; weekday < 7 && day.Before(days[i+1]); weekday++ {
				for _, minute := range minutes {
					instant := day.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339)
					if !yield(Instant(instant)) {
						return
					}
				}
				day = day.AddDate(0, 0, 1)
			}
		}
	}
}
