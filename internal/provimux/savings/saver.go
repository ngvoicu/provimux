package savings

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/MoeForge/moego/base64"
	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	log "github.com/sirupsen/logrus"
)

// metaValue is provimux:savings:v1:meta.
type metaValue struct {
	V         int    `json:"v"`
	CreatedAt string `json:"created_at"`
	FirstDay  string `json:"first_day"`
	KeySecret string `json:"key_secret"`
}

func decodeMeta(data []byte) (metaValue, []byte, error) {
	var meta metaValue
	if errDecode := json.Unmarshal(data, &meta); errDecode != nil {
		return metaValue{}, nil, errDecode
	}
	secret, errSecret := base64.StdEncoding.DecodeString(meta.KeySecret)
	if errSecret != nil || len(secret) < 16 {
		return metaValue{}, nil, fmt.Errorf("meta has no usable key_secret")
	}
	return meta, secret, nil
}

// formatTime is the answer's and the store's time format: RFC 3339 in UTC, as the other Provimux
// endpoints write it (provimuxTime).
func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// book is the prices in use now: the summaries Provimux holds, read at the gateway's clock.
func (r *recorder) book() *priceBook {
	version, _ := r.opts.dataset()
	return &priceBook{priceOf: r.opts.priceOf, changes: r.opts.priceChanges, at: r.opts.now(), held: version != ""}
}

func (r *recorder) logOnce(key, format string, args ...any) {
	if !r.logged[key] {
		r.logged[key] = true
		log.Errorf(format, args...)
	}
}

// failed records that a store call of the days failed (their read, meta, a day's write):
// recording.persistent is false until a round writes every day it has. The error is logged once per
// streak of failures. Under mu.
func (r *recorder) failed(err error) {
	if !r.failing {
		r.failing = true
		log.Errorf("savings: local store call failed; what was recorded stays in memory and is retried every round: %v", err)
	}
	r.wroteOnce, r.lastWriteOK = true, false
}

// succeeded ends a failure streak: every day of a round was written. Under mu.
func (r *recorder) succeeded() {
	if r.failing {
		r.failing = false
		log.Info("savings: local store writes succeed again")
	}
	r.wroteOnce, r.lastWriteOK = true, true
}

// drainLocked moves the incoming deltas into r.deltas, then drops the oldest days beyond
// maxMemoryDays (the store off or failing for a long time). Under mu.
func (r *recorder) drainLocked() {
	var incoming map[string]*deltaDay
	r.inMu.Lock()
	if len(r.incoming) > 0 {
		incoming, r.incoming = r.incoming, map[string]*deltaDay{}
	}
	r.inMu.Unlock()
	for day, d := range incoming {
		if mine := r.deltas[day]; mine != nil {
			mine.addAll(d)
		} else {
			r.deltas[day] = d
		}
	}
	if len(r.deltas) <= r.opts.maxMemoryDays {
		return
	}
	days := slices.Sorted(maps.Keys(r.deltas))
	for _, day := range days[:len(days)-r.opts.maxMemoryDays] {
		delete(r.deltas, day)
	}
	if !r.dropped {
		r.dropped = true
		log.Warnf("savings: more than %d days are waiting for the local store; the oldest were dropped", r.opts.maxMemoryDays)
	}
}

// storeState is what a round or a query read of a store's meta.
type storeState struct {
	secret []byte    // the store's key secret; the process's when meta does not decode
	meta   metaValue // valid when metaOK
	metaOK bool
}

// readState reads meta. With create, a store without meta gets one: the process's secret and firstDay
// (KVSetNX, then the value that won). Under mu.
func (r *recorder) readState(ctx context.Context, store localStore, create bool, firstDay string) (storeState, error) {
	values, found, errGet := store.KVMGet(ctx, metaKey)
	if errGet == nil && (len(values) != 1 || len(found) != 1) {
		errGet = fmt.Errorf("multi-get returned %d values for 1 key", len(values))
	}
	if errGet != nil {
		return storeState{}, errGet
	}
	state := storeState{secret: r.secret}
	metaData, metaFound := values[0], found[0]
	if !metaFound && create {
		meta := metaValue{V: 1, CreatedAt: formatTime(r.opts.now()), FirstDay: firstDay, KeySecret: base64.StdEncoding.EncodeToString(r.secret)}
		data, errEncode := json.Marshal(meta)
		if errEncode != nil {
			return storeState{}, errEncode
		}
		if _, errSet := store.KVSetNX(ctx, metaKey, data, 0); errSet != nil {
			return storeState{}, errSet
		}
		var errRead error
		if metaData, metaFound, errRead = store.KVGet(ctx, metaKey); errRead != nil {
			return storeState{}, errRead
		}
	}
	if metaFound {
		if meta, secret, errMeta := decodeMeta(metaData); errMeta == nil {
			state.meta, state.secret, state.metaOK = meta, secret, true
		} else {
			r.logOnce(metaKey, "savings: %s does not decode; key ids use this process's secret", metaKey)
		}
	}
	return state, nil
}

// readDays reads days from the store in one call: a day absent from the answer is not in the store;
// a day that does not decode is nil (logged once, never overwritten, skipped by reads).
func (r *recorder) readDays(ctx context.Context, store localStore, days []string) (map[string]*dayRows, error) {
	out := make(map[string]*dayRows, len(days))
	if len(days) == 0 {
		return out, nil
	}
	keys := make([]string, len(days))
	for i, day := range days {
		keys[i] = dayKey(day)
	}
	values, found, errGet := store.KVMGet(ctx, keys...)
	if errGet == nil && (len(values) != len(keys) || len(found) != len(keys)) {
		errGet = fmt.Errorf("multi-get returned %d values for %d keys", len(values), len(keys))
	}
	if errGet != nil {
		return nil, errGet
	}
	for i, day := range days {
		if !found[i] {
			continue
		}
		decoded, errDecode := decodeDay(values[i])
		if errDecode != nil {
			r.logOnce(dayKey(day), "savings: %s does not decode; it is kept as it is and skipped", dayKey(day))
			out[day] = nil
			continue
		}
		out[day] = decoded
	}
	return out, nil
}

// newDayRowsNow is an empty day in the zone in use now.
func (r *recorder) newDayRowsNow() *dayRows {
	_, offset := r.opts.now().In(r.location()).Zone()
	return newDayRows(r.location().String(), offset)
}

// saveRound is one round of the saver (01-recording.md section 5), all of it under mu: read meta and
// the days with deltas from the store in use now; move first_day back first when a day is earlier
// (an index too early is harmless, one too late hides a day from period=all); then for each day add
// the deltas, give rows without a price one, write the day, and only once the write succeeded forget
// those deltas. A failed read or write keeps them for the next round.
func (r *recorder) saveRound(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drainLocked()
	if len(r.deltas) == 0 {
		return
	}
	work := slices.Sorted(maps.Keys(r.deltas))

	store, errStore := r.opts.store()
	if errStore != nil || store == nil {
		if errStore != nil {
			log.Debugf("savings: local store unavailable: %v", errStore)
		}
		return // the deltas wait in memory
	}
	state, errState := r.readState(ctx, store, true, work[0])
	if errState != nil {
		r.failed(errState)
		return
	}
	stored, errDays := r.readDays(ctx, store, work)
	if errDays != nil {
		r.failed(errDays)
		return
	}
	// The index before the days: no day is written while meta's first_day is later than it.
	if errFirst := r.moveFirstDay(ctx, store, state, work[0]); errFirst != nil {
		r.failed(errFirst)
		return
	}
	book := r.book()
	wrote, failedAny := false, false
	for _, day := range work {
		rows, inStore := stored[day]
		if inStore && rows == nil {
			continue // does not decode: never overwritten; its deltas stay in memory
		}
		if rows == nil {
			rows = r.newDayRowsNow()
		}
		rows.mergePending(r.deltas[day].rows, state.secret)
		rows.mergeAsked(r.deltas[day].asked)
		rows.assignPrices(book)
		data, errEncode := rows.encode(day)
		if errEncode != nil {
			log.Errorf("savings: encode %s: %v", dayKey(day), errEncode)
			continue
		}
		if _, errSet := store.KVSet(ctx, dayKey(day), data, kvstore.KVSetOptions{}); errSet != nil {
			r.failed(errSet)
			failedAny = true
			continue
		}
		delete(r.deltas, day) // only now: the store holds them
		wrote = true
		r.lastSavedAt = r.opts.now()
	}
	if wrote && !failedAny {
		r.succeeded()
	}
}

// moveFirstDay writes meta again when a day before its first_day is about to be written. Under mu.
func (r *recorder) moveFirstDay(ctx context.Context, store localStore, state storeState, earliest string) error {
	if !state.metaOK || state.meta.FirstDay == "" || earliest >= state.meta.FirstDay {
		return nil
	}
	meta := state.meta
	meta.FirstDay = earliest
	data, errEncode := json.Marshal(meta)
	if errEncode != nil {
		return errEncode
	}
	_, errSet := store.KVSet(ctx, metaKey, data, kvstore.KVSetOptions{})
	return errSet
}
