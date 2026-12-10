package savings

import (
	"context"
	"time"
)

// Query answers a request from memory and the store. It writes nothing and starts no download.
func Query(ctx context.Context, request Request) (*Response, error) {
	return defaultRecorder.query(ctx, request)
}

// queryDay is one day of the range as the answer sees it: what the store holds plus the deltas.
type queryDay struct {
	day  string
	rows *dayRows
}

// query answers under mu, the lock every save round holds for its whole length: the store is read
// and the deltas added with no write in between, so each request is counted once. Rows read from the
// store keep their recorded prices, and a row only in the deltas the price decided when its first answer was recorded;
// a row without one is unpriced. Nothing is priced from the summary held at the read (02-prices.md section 5).
func (r *recorder) query(ctx context.Context, req Request) (*Response, error) {
	if r.v2 != nil {
		return r.queryReceipts(ctx, req)
	}
	now := r.opts.now()
	loc := r.location()
	local := now.In(loc)
	todayDate := civil(local.Year(), local.Month(), local.Day())
	_, offset := local.Zone()

	r.mu.Lock()
	defer r.mu.Unlock()
	r.drainLocked()

	store, errStore := r.opts.store()
	if errStore != nil {
		return nil, ErrStoreUnavailable
	}

	state := storeState{secret: r.secret}
	if store != nil {
		var errState error
		if state, errState = r.readState(ctx, store, false, ""); errState != nil {
			return nil, ErrStoreUnavailable
		}
	}

	since := ""
	for day := range r.deltas {
		if since == "" || day < since {
			since = day
		}
	}
	if state.metaOK && state.meta.FirstDay != "" && (since == "" || state.meta.FirstDay < since) {
		since = state.meta.FirstDay
	}

	from, to := resolveRange(req, todayDate, since)
	var days []string
	for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
		days = append(days, d.Format(time.DateOnly))
	}

	stored := map[string]*dayRows{}
	if store != nil {
		var errRead error
		if stored, errRead = r.readDays(ctx, store, days); errRead != nil {
			return nil, ErrStoreUnavailable
		}
	}

	var assembled []queryDay
	for _, day := range days {
		rows, inStore := stored[day]
		if inStore && rows == nil {
			continue // a value that does not decode: reads skip the day
		}
		deltas := r.deltas[day]
		if rows == nil {
			if deltas == nil {
				continue
			}
			rows = newDayRows(loc.String(), offset)
		}
		if deltas != nil {
			// The deltas' rows take the prices decided when their first answers were recorded; nothing is priced here.
			rows.mergePending(deltas, state.secret)
			rows.mergeAsked(deltas.asked)
		}
		if len(rows.rows) > 0 {
			assembled = append(assembled, queryDay{day: day, rows: rows})
		}
	}

	answer := build(req, assembled)
	if req.IncludeRequested {
		answer.RequestedModels = requestedModelsOf(assembled)
	}
	answer.ObservedAt = formatTime(now)
	answer.Timezone = loc.String()
	answer.UTCOffsetSeconds = offset
	answer.Today = todayDate.Format(time.DateOnly)
	answer.Range = Range{From: from.Format(time.DateOnly), To: to.Format(time.DateOnly)}
	if req.Period != "" {
		period := req.Period
		answer.Range.Period = &period
	}
	if since != "" {
		answer.Recording.Since = &since
	}
	answer.Recording.Persistent = store != nil && (!r.wroteOnce || r.lastWriteOK)
	if !r.lastSavedAt.IsZero() {
		saved := formatTime(r.lastSavedAt)
		answer.Recording.SavedAt = &saved
	}
	answer.Prices = Prices{
		Currency:     "USD",
		Rates:        ratesBase,
		ProvidersDev: ProvidersDevSource{URL: providersDevURL},
	}
	if version, generated := r.opts.dataset(); version != "" {
		answer.Prices.ProvidersDev.DatasetVersion = &version
		if !generated.IsZero() {
			at := formatTime(generated)
			answer.Prices.ProvidersDev.GeneratedAt = &at
		}
	}
	return answer, nil
}
