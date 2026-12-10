package savings

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Limits of the endpoint (openapi.yaml).
const (
	maxRangeDays     = 3660
	maxGroups        = 8
	maxDimensions    = 4
	maxBreakdownRows = 2000
	maxModels        = 500
)

// ratesBase is prices.rates: estimates use each model's base list rate (02-prices.md section 7).
const ratesBase = "base"

var periods = []string{"today", "yesterday", "7d", "30d", "month", "last_month", "year", "all"}

var dimensions = []string{"day", "month", "kind", "provider", "host", "model", "key"}

// Request is a parsed query: a period or a from/to pair, the group values, the filters.
// A nil filter is absent; a pointer to "" is present and empty.
type Request struct {
	Period                           string
	From, To                         string
	Groups                           [][]string
	Kind, Provider, Host, Model, Key *string
	// IncludeRequested adds requested_models (include=requested_models).
	IncludeRequested bool
}

// ParseRequest reads the endpoint's query. Its error text is the 400 answer's message.
func ParseRequest(values url.Values) (Request, error) {
	var req Request
	_, hasPeriod := values["period"]
	_, hasFrom := values["from"]
	_, hasTo := values["to"]
	switch {
	case hasPeriod && (hasFrom || hasTo):
		return Request{}, errors.New("period: not allowed together with from and to")
	case hasFrom != hasTo:
		return Request{}, errors.New("from, to: both or neither")
	case hasFrom:
		from, errFrom := parseDay(values.Get("from"))
		if errFrom != nil {
			return Request{}, fmt.Errorf("from: %w", errFrom)
		}
		to, errTo := parseDay(values.Get("to"))
		if errTo != nil {
			return Request{}, fmt.Errorf("to: %w", errTo)
		}
		if to.Before(from) {
			return Request{}, errors.New("to: before from")
		}
		if days := daysBetween(from, to); days > maxRangeDays {
			return Request{}, fmt.Errorf("to: more than %d days after from", maxRangeDays)
		}
		req.From, req.To = values.Get("from"), values.Get("to")
	case hasPeriod:
		req.Period = values.Get("period")
		if !slices.Contains(periods, req.Period) {
			return Request{}, fmt.Errorf("period: unknown value %q", req.Period)
		}
	default:
		req.Period = "month"
	}

	groups := values["group"]
	if len(groups) > maxGroups {
		return Request{}, fmt.Errorf("group: more than %d values", maxGroups)
	}
	for _, value := range groups {
		by := strings.Split(value, ",")
		if len(by) > maxDimensions {
			return Request{}, fmt.Errorf("group: more than %d dimensions in %q", maxDimensions, value)
		}
		for i, dimension := range by {
			if !slices.Contains(dimensions, dimension) {
				return Request{}, fmt.Errorf("group: unknown dimension %q", dimension)
			}
			if slices.Contains(by[:i], dimension) {
				return Request{}, fmt.Errorf("group: dimension %q repeated in %q", dimension, value)
			}
		}
		if slices.Contains(by, "day") && slices.Contains(by, "month") {
			return Request{}, fmt.Errorf("group: day and month together in %q", value)
		}
		req.Groups = append(req.Groups, by)
	}

	filter := func(name string, lower bool) *string {
		if _, ok := values[name]; !ok {
			return nil
		}
		v := values.Get(name)
		if lower {
			v = strings.ToLower(v)
		}
		return &v
	}
	req.Kind = filter("kind", false)
	req.Provider = filter("provider", true)
	req.Host = filter("host", true)
	req.Model = filter("model", true)
	req.Key = filter("key", false)
	for _, value := range values["include"] {
		for _, part := range strings.Split(value, ",") {
			switch strings.TrimSpace(part) {
			case "requested_models":
				req.IncludeRequested = true
			case "":
			default:
				return Request{}, fmt.Errorf("include: unknown value %q", part)
			}
		}
	}
	return req, nil
}

// civil is a calendar date, computed at noon UTC so that day arithmetic never meets a 23 or 25 hour day.
func civil(year int, month time.Month, day int) time.Time {
	return time.Date(year, month, day, 12, 0, 0, 0, time.UTC)
}

func parseDay(value string) (time.Time, error) {
	if len(value) != 10 {
		return time.Time{}, fmt.Errorf("%q is not YYYY-MM-DD", value)
	}
	t, errParse := time.Parse(time.DateOnly, value)
	if errParse != nil {
		return time.Time{}, fmt.Errorf("%q is not a calendar day", value)
	}
	return civil(t.Year(), t.Month(), t.Day()), nil
}

func daysBetween(from, to time.Time) int { return int(to.Sub(from).Hours()/24 + 0.5) }

// resolveRange is 03-endpoint.md section 2, on calendar dates of the server's zone.
func resolveRange(req Request, today time.Time, since string) (time.Time, time.Time) {
	if req.Period == "" {
		from, _ := parseDay(req.From)
		to, _ := parseDay(req.To)
		return from, to
	}
	y, m, d := today.Date()
	switch req.Period {
	case "today":
		return today, today
	case "yesterday":
		yesterday := civil(y, m, d-1)
		return yesterday, yesterday
	case "7d":
		return civil(y, m, d-6), today
	case "30d":
		return civil(y, m, d-29), today
	case "last_month":
		return civil(y, m-1, 1), civil(y, m, 0)
	case "year":
		return civil(y, time.January, 1), today
	case "all":
		if first, errParse := parseDay(since); errParse == nil && first.Before(today) {
			return first, today
		}
		return today, today
	default: // month
		return civil(y, m, 1), today
	}
}
