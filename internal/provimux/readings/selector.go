package readings

import (
	"reflect"
	"slices"
)

type matchState uint8

const (
	noMatch matchState = iota
	matches
	missing
)

// Select returns the first applicable nullable value, or nil when the available facts
// do not establish an answer.
func Select[T any](table Table[*T], facts Facts) *T {
	return SelectProjected(table, facts, func(value *T) *T { return value })
}

// SelectProjected compares the requested projection across all compatible outcomes.
func SelectProjected[T, P any](table Table[T], facts Facts, project func(T) *P) *P {
	return selectRows(table, facts.normalized(), project)
}

func match(when When, facts Facts) (matchState, factKey) {
	var first factKey
	factStrings := facts.strings()
	for key, expected := range when.strings() {
		if expected != nil && factStrings[key] != nil && *expected != *factStrings[key] {
			return noMatch, 0
		}
		if expected != nil && factStrings[key] == nil && first == 0 {
			first = factKey(key + 1)
		}
	}
	for _, test := range []struct {
		key   factKey
		state matchState
	}{
		{batchKey, compare(when.Batch, facts.Batch, func(w, f bool) bool { return w == f })},
		{inputKey, compare(when.ContextTokensGT, facts.InputTokens, func(w, f int64) bool { return f > w })},
		{atKey, matchTime(when, facts.At)},
	} {
		if test.state == noMatch {
			return noMatch, 0
		}
		if test.state == missing && first == 0 {
			first = test.key
		}
	}
	if first != 0 {
		return missing, first
	}
	return matches, 0
}

func selectRows[T, P any](table Table[T], facts Facts, project func(T) *P) *P {
	for i, row := range table {
		state, key := match(row.When, facts)
		switch state {
		case matches:
			return project(row.Value)
		case missing:
			var agreed *P
			first := true
			remaining := table[i:]
			for candidate := range representatives(key, facts, len(remaining), func(i int) When { return remaining[i].When }) {
				outcome := selectRows(remaining, candidate, project)
				if !first && !reflect.DeepEqual(agreed, outcome) {
					return nil
				}
				agreed, first = outcome, false
			}
			return agreed
		}
	}
	return nil
}

// Applies reports whether the facts establish every prerequisite of an option.
func (w When) Applies(f Facts) bool {
	state, _ := match(w, f.normalized())
	return state == matches
}

// SelectPrice applies the snapshot time boundary before selecting a native rate.
func SelectPrice(table Table[*float64], facts Facts, generatedAt Instant) *float64 {
	facts = facts.normalized()
	if !facts.coveredBy(generatedAt) {
		return nil
	}
	return selectRows(table, facts, func(rate *float64) *float64 { return rate })
}

func compare[T any](when, fact *T, accepts func(T, T) bool) matchState {
	switch {
	case when == nil:
		return matches
	case fact == nil:
		return missing
	case accepts(*when, *fact):
		return matches
	default:
		return noMatch
	}
}

func matchTime(when When, at *Instant) matchState {
	if when.DateRange == nil && when.UTCWindow == nil {
		return matches
	}
	if at == nil {
		return missing
	}
	day := string(*at)[:10]
	if r := when.DateRange; r != nil && (r.From != nil && day < *r.From || r.Until != nil && day >= *r.Until) {
		return noMatch
	}
	if w := when.UTCWindow; w != nil {
		t, _ := at.calendar()
		minute := t.Hour()*60 + t.Minute()
		if !slices.Contains(w.Days, (int(t.Weekday())+6)%7+1) || minute < w.Start || minute >= w.End {
			return noMatch
		}
	}
	return matches
}
