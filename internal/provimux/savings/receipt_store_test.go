package savings

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
)

type faultReceiptStore struct {
	*kvstore.BoltStore
	unreadable, failWrites, loseAck bool
}

func (s *faultReceiptStore) ProvimuxRange(ctx context.Context, prefix, from, to string, visit func(string, []byte) bool) error {
	if s.unreadable {
		return fmt.Errorf("unavailable")
	}
	return s.BoltStore.ProvimuxRange(ctx, prefix, from, to, visit)
}

func (s *faultReceiptStore) KVSetNX(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error) {
	if s.failWrites {
		return false, fmt.Errorf("unavailable")
	}
	wrote, err := s.BoltStore.KVSetNX(ctx, key, value, ttl)
	if wrote && s.loseAck {
		s.loseAck = false
		return false, fmt.Errorf("lost acknowledgement")
	}
	return wrote, err
}

func testReceipt(day, model string) receipt {
	one := new(1.0)
	return receipt{V: 2, ID: uuid.NewString(), Day: day, TZ: "UTC", Model: model, Provider: "claude",
		Kind: "oauth", Outcome: "success", Primary: true, Basis: "per_use",
		Amounts: receiptAmounts{Listed: &textAmounts{Total: one, WithoutCache: one}, Charged: &textAmounts{Total: one}},
	}
}

func receiptQuery(t *testing.T, r *recorder, period string) *Response {
	t.Helper()
	answer, err := r.query(t.Context(), Request{Period: period})
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

func TestReceiptOutageLimitLostAcknowledgementAndRestart(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) // date-safe: fixed day for outage coverage
	day := now.Format(time.DateOnly)
	path := filepath.Join(t.TempDir(), "kv.db")
	bolt, err := kvstore.OpenBoltStore(path)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := &faultReceiptStore{BoltStore: bolt}
	r := newRecorder(options{useReceipts: true, now: func() time.Time { return now }, location: time.UTC, store: func() (localStore, error) { return wrapper, nil }})
	r.changeScopeLocked(true, "")
	wrapper.failWrites = true
	inputs := make([]receipt, maxPendingReceipts+1)
	for i := range inputs {
		inputs[i] = testReceipt(day, "m")
		r.admitReceipt(inputs[i], "")
	}
	r.admitReceipt(inputs[0], "")
	r.saveReceipts(t.Context())
	a := receiptQuery(t, r, "today")
	if a.Totals.Requests != 4096 || a.Recording.PendingReceipts != 4096 || a.Recording.RejectedSubmissions != 1 || !a.Recording.Partial ||
		a.Recording.CoverageGap == nil || *a.Recording.CoverageGap != (CoverageGap{From: day, To: day}) {
		t.Fatalf("outage totals=%+v recording=%+v", a.Totals, a.Recording)
	}
	wrapper.unreadable = true
	unavailable, err := r.query(t.Context(), Request{Period: "today"})
	if err != ErrStoreUnavailable || unavailable.Recording.PendingReceipts != 4096 {
		t.Fatalf("read outage: %+v, %v", unavailable, err)
	}
	wrapper.unreadable, wrapper.failWrites, wrapper.loseAck = false, false, true
	r.saveReceipts(t.Context())
	a = receiptQuery(t, r, "today")
	if a.Totals.Requests != 4096 || a.Recording.PendingReceipts != 4096 {
		t.Fatalf("lost ack double-counted: %+v", a.Recording)
	}
	for _, input := range inputs[:4096] {
		r.admitReceipt(input, "")
	}
	r.saveReceipts(t.Context())
	if err := bolt.Close(); err != nil {
		t.Fatal(err)
	}
	bolt, err = kvstore.OpenBoltStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bolt.Close() })
	r = newRecorder(options{useReceipts: true, now: func() time.Time { return now }, location: time.UTC, store: func() (localStore, error) { return bolt, nil }})
	r.changeScopeLocked(true, "")
	a = receiptQuery(t, r, "all")
	if a.Totals.Requests != 4096 || a.Totals.Valuations.Charged.Total.USD != 4096 || a.Recording.PendingReceipts != 0 ||
		a.Recording.RejectedSubmissions != 0 || !a.Recording.Partial || a.Recording.CoverageGap == nil {
		t.Fatalf("restart totals=%+v recording=%+v", a.Totals, a.Recording)
	}
	count := 0
	if err := bolt.ProvimuxRange(t.Context(), receiptPrefix, "", "", func(_ string, _ []byte) bool { count++; return true }); err != nil || count != 4096 {
		t.Fatalf("receipt keys = %d, %v", count, err)
	}
	conflict := inputs[0]
	conflict.Model = "conflicting"
	r.admitReceipt(conflict, "")
	r.saveReceipts(t.Context())
	a = receiptQuery(t, r, "all")
	if a.Totals.Requests != 4096 || !a.Recording.IntegrityError || a.Recording.PendingReceipts != 1 {
		t.Fatalf("conflicting receipt: %+v", a.Recording)
	}
}

func TestReceiptMemoryOnlyBounds(t *testing.T) {
	base := time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC) // date-safe: fixed date for 401 civil days
	now := base.AddDate(0, 0, 1)
	r := newRecorder(options{useReceipts: true, now: func() time.Time { return now }, location: time.UTC})
	for i := range 4096 {
		r.admitReceipt(testReceipt(base.Format(time.DateOnly), fmt.Sprintf("model-%d", i)), "")
	}
	r.admitReceipt(testReceipt(now.Format(time.DateOnly), "m"), "")
	check := func(today, all int64) {
		t.Helper()
		a := receiptQuery(t, r, "today")
		b := receiptQuery(t, r, "all")
		if a.Totals.Requests != today || b.Totals.Requests != all || b.Totals.Valuations.Charged.Total.USD != float64(all) ||
			b.Recording.Persistent || b.Recording.PendingReceipts != 0 || b.Recording.RejectedSubmissions != 0 || b.Recording.CoverageGap != nil {
			t.Fatalf("memory today=%d overall=%d recording=%+v", a.Totals.Requests, b.Totals.Requests, b.Recording)
		}
	}
	check(1, 4097)
	rows := r.v2.memory[base.Format(time.DateOnly)]
	var other float64
	for key, row := range rows.rows {
		if key.folded() {
			other += row.settled.valuations.Charged.Total.USD
		}
	}
	if rows.regular != 2000 || other != 2096 {
		t.Fatalf("rows=%d overflow money=%v", rows.regular, other)
	}
	r.admitReceipt(testReceipt(now.Format(time.DateOnly), "m"), "")
	check(2, 4098)
	for i := 2; i <= 400; i++ {
		now = base.AddDate(0, 0, i)
		r.admitReceipt(testReceipt(now.Format(time.DateOnly), "m"), "")
	}
	check(1, 401)
	if len(r.v2.memory) != 400 || r.v2.memory[base.Format(time.DateOnly)] != nil {
		t.Fatalf("days=%d, day one still retained", len(r.v2.memory))
	}
}

func TestReceiptMixedV1V2AndStoreHandoff(t *testing.T) {
	location, err := time.LoadLocation("Europe/Bucharest")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 25, 3, 30, 0, 0, location) // date-safe: fixed DST fall-back day
	day := now.Format(time.DateOnly)
	bolt, err := kvstore.OpenBoltStore(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bolt.Close() })
	wrapper := &faultReceiptStore{BoltStore: bolt}
	r := newRecorder(options{useReceipts: true, now: func() time.Time { return now }, location: location, store: func() (localStore, error) { return wrapper, nil }})
	r.changeScopeLocked(true, "")
	legacy := []byte(fmt.Sprintf(`{"v":1,"day":%q,"tz":"Europe/Bucharest","utc_offset":10800,"keys":{},"prices":{},"rows":[{"k":"oauth","p":"claude","m":"legacy","n":{"req":2}}]}`, day))
	if _, err := bolt.KVSetNX(t.Context(), dayKey(day), legacy, 0); err != nil {
		t.Fatal(err)
	}
	if got := receiptQuery(t, r, "all").Totals.Requests; got != 2 {
		t.Fatalf("v1-only got %d", got)
	}
	first, second := testReceipt(day, "same"), testReceipt(day, "same")
	first.Rates, second.Rates = &UnitRates{Input: new(1.0)}, &UnitRates{Input: new(2.0)}
	r.admitReceipt(first, "test-client-key-123456")
	r.saveReceipts(t.Context())
	wrapper.failWrites = true
	r.admitReceipt(second, "")
	r.saveReceipts(t.Context())
	a := receiptQuery(t, r, "all")
	if a.Totals.Requests != 4 || len(a.Models) != 3 || a.Models[1].RowID == a.Models[2].RowID {
		t.Fatalf("mixed models=%+v totals=%+v", a.Models, a.Totals)
	}
	again := receiptQuery(t, r, "all")
	for i := range a.Models {
		if a.Models[i].RowID != again.Models[i].RowID {
			t.Fatal("model row changed identity on repeat query")
		}
	}
	r.changeScopeLocked(false, "")
	a = receiptQuery(t, r, "all")
	if a.Totals.Requests != 1 || a.Recording.PendingReceipts != 0 || a.Recording.Persistent {
		t.Fatalf("handoff to memory: %+v", a.Recording)
	}
	wrapper.failWrites = false
	r.changeScopeLocked(true, "")
	if got := receiptQuery(t, r, "all").Totals.Requests; got != 3 {
		t.Fatalf("reattached Bolt got %d", got)
	}
	r.admitReceipt(testReceipt(day, "new"), "")
	r.saveReceipts(t.Context())
	data, found, err := bolt.KVGet(t.Context(), dayKey(day))
	if err != nil || !found || !bytes.Equal(legacy, data) {
		t.Fatalf("v1 bytes changed: %v", err)
	}
	data, found, err = bolt.KVGet(t.Context(), receiptPrefix+day+":"+first.ID)
	var actual receipt
	if err != nil || !found || json.Unmarshal(data, &actual) != nil || actual.KeyID != keyID(r.v2.secret, "test-client-key-123456") {
		t.Fatalf("receipt HMAC identity: %v", err)
	}
	_, found, err = bolt.KVGet(t.Context(), receiptPrefix+day+":"+second.ID)
	if err != nil || found || receiptQuery(t, r, "all").Totals.Requests != 4 {
		t.Fatalf("synthetic receipt or missing new turn: %v", err)
	}
}

func TestReceiptBusyMonth(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC) // date-safe: fixed synthetic month
	now := base.AddDate(0, 0, 29)
	bolt, err := kvstore.OpenBoltStore(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bolt.Close() })
	r := newRecorder(options{useReceipts: true, now: func() time.Time { return now }, location: time.UTC, store: func() (localStore, error) { return bolt, nil }})
	r.changeScopeLocked(true, "")
	for offset := range 30 {
		for i := range 175 {
			rec := testReceipt(base.AddDate(0, 0, offset).Format(time.DateOnly), fmt.Sprintf("model-%d", i%10))
			r.admitReceipt(rec, "")
		}
		r.saveReceipts(t.Context())
	}
	var bytes, count int
	if err := bolt.ProvimuxRange(t.Context(), receiptPrefix, "", "", func(_ string, raw []byte) bool {
		bytes += len(raw)
		count++
		return true
	}); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got := receiptQuery(t, r, "month")
	elapsed := time.Since(start)
	if got.Totals.Requests != 5250 || count != 5250 {
		t.Fatalf("busy month rows=%d, receipts=%d", got.Totals.Requests, count)
	}
	t.Logf("%d receipts, %d JSON bytes, %.1f bytes/receipt, query %s", count, bytes, float64(bytes)/float64(count), elapsed)
}

func TestReceiptCrossDayUUIDConflictLostAckAndReopen(t *testing.T) {
	// date-safe: fixed two consecutive UTC days for cross-day UUID conflict checks.
	day1Time := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	day2Time := day1Time.AddDate(0, 0, 1)
	now := day1Time
	day1 := day1Time.Format(time.DateOnly)
	day2 := day2Time.Format(time.DateOnly)

	path := filepath.Join(t.TempDir(), "conflict.db")
	bolt, err := kvstore.OpenBoltStore(path)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := &faultReceiptStore{BoltStore: bolt}
	r := newRecorder(options{
		useReceipts: true,
		now:         func() time.Time { return now },
		location:    time.UTC,
		store:       func() (localStore, error) { return wrapper, nil },
	})
	r.changeScopeLocked(true, path)

	// 1. Persist and acknowledge a $1 receipt on day 1, exercising lost ack on the receipt write.
	first := testReceipt(day1, "first-model")
	r.admitReceipt(first, "")
	// Lose ack on anchor write first, then retry cleanly.
	wrapper.loseAck = true
	r.saveReceipts(t.Context())
	a := receiptQuery(t, r, "all")
	if a.Totals.Requests != 1 || a.Totals.Valuations.Charged.Total.USD != 1 || a.Recording.IntegrityError || a.Recording.PendingReceipts != 1 {
		t.Fatalf("after lost anchor ack: totals=%+v recording=%+v", a.Totals, a.Recording)
	}
	// Lose ack on the receipt key write itself, then retry cleanly.
	wrapper.loseAck = true
	r.saveReceipts(t.Context())
	a = receiptQuery(t, r, "all")
	if a.Totals.Requests != 1 || a.Totals.Valuations.Charged.Total.USD != 1 || a.Recording.IntegrityError || a.Recording.PendingReceipts != 1 {
		t.Fatalf("after lost receipt ack: totals=%+v recording=%+v", a.Totals, a.Recording)
	}
	r.saveReceipts(t.Context())
	a = receiptQuery(t, r, "all")
	if a.Totals.Requests != 1 || a.Totals.Valuations.Charged.Total.USD != 1 || a.Recording.IntegrityError || a.Recording.PendingReceipts != 0 {
		t.Fatalf("after day-1 ack: totals=%+v recording=%+v", a.Totals, a.Recording)
	}

	// 2. Same-day identical redelivery after acknowledgement stays idempotent with integrity_error=false.
	r.admitReceipt(first, "")
	r.saveReceipts(t.Context())
	a = receiptQuery(t, r, "all")
	if a.Totals.Requests != 1 || a.Totals.Valuations.Charged.Total.USD != 1 || a.Recording.IntegrityError || a.Recording.PendingReceipts != 0 {
		t.Fatalf("same-day identical redelivery: totals=%+v recording=%+v", a.Totals, a.Recording)
	}

	// 3. Submit the SAME UUID with a conflicting model and day 2 (exact T-1516 reproducer).
	now = day2Time
	other := first
	other.Day = day2
	other.Model = "different-model"
	r.admitReceipt(other, "")

	// Even before saveReceipts runs, a day-2-only query must not fold the conflicting receipt.
	day2BeforeSave := receiptQuery(t, r, "today")
	if day2BeforeSave.Totals.Requests != 0 || day2BeforeSave.Totals.Valuations.Charged.Total.USD != 0 || !day2BeforeSave.Recording.IntegrityError {
		t.Fatalf("day-2 query before save: totals=%+v recording=%+v", day2BeforeSave.Totals, day2BeforeSave.Recording)
	}

	r.saveReceipts(t.Context())

	// No day-2 receipt key may be written to Bolt.
	if _, found, err := bolt.KVGet(t.Context(), receiptPrefix+day2+":"+first.ID); err != nil || found {
		t.Fatalf("conflicting day-2 receipt was persisted: found=%v err=%v", found, err)
	}
	// All-time query must report 1 request, $1, integrity_error=true, pending_receipts=1.
	all := receiptQuery(t, r, "all")
	if all.Totals.Requests != 1 || all.Totals.Valuations.Charged.Total.USD != 1 || !all.Recording.IntegrityError || !all.Recording.Partial || all.Recording.PendingReceipts != 1 {
		t.Fatalf("all-time after cross-day conflict: totals=%+v recording=%+v", all.Totals, all.Recording)
	}
	// Day-2 query must report 0 requests, $0, integrity_error=true.
	today := receiptQuery(t, r, "today")
	if today.Totals.Requests != 0 || today.Totals.Valuations.Charged.Total.USD != 0 || !today.Recording.IntegrityError {
		t.Fatalf("day-2 after cross-day conflict: totals=%+v recording=%+v", today.Totals, today.Recording)
	}

	// 4. Reopening the Bolt store preserves integrity_error=true and single-count / $1 invariants.
	if err := bolt.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := kvstore.OpenBoltStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	r2 := newRecorder(options{
		useReceipts: true,
		now:         func() time.Time { return now },
		location:    time.UTC,
		store:       func() (localStore, error) { return reopened, nil },
	})
	r2.changeScopeLocked(true, path)
	afterReopen := receiptQuery(t, r2, "all")
	if afterReopen.Totals.Requests != 1 || afterReopen.Totals.Valuations.Charged.Total.USD != 1 ||
		!afterReopen.Recording.IntegrityError || !afterReopen.Recording.Partial || afterReopen.Recording.PendingReceipts != 0 {
		t.Fatalf("after reopen: totals=%+v recording=%+v", afterReopen.Totals, afterReopen.Recording)
	}
	// Verify retired prices.openrouter and prices.provimux placeholders are absent on v2 responses.
	rawResp, err := json.Marshal(afterReopen)
	if err != nil {
		t.Fatal(err)
	}
	var respObj map[string]any
	if err := json.Unmarshal(rawResp, &respObj); err != nil {
		t.Fatal(err)
	}
	pricesObj, _ := respObj["prices"].(map[string]any)
	for _, retired := range []string{"openrouter", "provimux"} {
		if _, exists := pricesObj[retired]; exists {
			t.Fatalf("v2 response still includes retired prices.%s: %s", retired, rawResp)
		}
	}
	if pricesObj["currency"] != "USD" || pricesObj["rates"] != "conditional" || pricesObj["providers_dev"] == nil {
		t.Fatalf("v2 response prices object malformed: %v", pricesObj)
	}
	count := 0
	if err := reopened.ProvimuxRange(t.Context(), receiptPrefix, "", "", func(_ string, _ []byte) bool { count++; return true }); err != nil || count != 1 {
		t.Fatalf("stored receipt count after reopen = %d, err=%v", count, err)
	}
}

func TestReceiptQueryDefenseInDepthDeduplicatesStoredCrossDayIDs(t *testing.T) {
	// date-safe: fixed consecutive UTC days for query-time duplicate-ID deduplication.
	day1Time := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	day2Time := day1Time.AddDate(0, 0, 1)
	day1 := day1Time.Format(time.DateOnly)
	day2 := day2Time.Format(time.DateOnly)

	bolt, err := kvstore.OpenBoltStore(filepath.Join(t.TempDir(), "dup.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bolt.Close() })

	first := testReceipt(day1, "earliest-model")
	second := first
	second.Day = day2
	second.Model = "duplicate-later-model"
	raw1, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	raw2, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bolt.KVSetNX(t.Context(), receiptPrefix+day1+":"+first.ID, raw1, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := bolt.KVSetNX(t.Context(), receiptPrefix+day2+":"+second.ID, raw2, 0); err != nil {
		t.Fatal(err)
	}

	r := newRecorder(options{
		useReceipts: true,
		now:         func() time.Time { return day2Time },
		location:    time.UTC,
		store:       func() (localStore, error) { return bolt, nil },
	})
	r.changeScopeLocked(true, "")
	got := receiptQuery(t, r, "all")
	if got.Totals.Requests != 1 || got.Totals.Valuations.Charged.Total.USD != 1 || !got.Recording.IntegrityError || !got.Recording.Partial {
		t.Fatalf("query-time dedup: totals=%+v recording=%+v", got.Totals, got.Recording)
	}
	if len(got.Models) != 1 || got.Models[0].Model != "earliest-model" {
		t.Fatalf("query-time dedup kept wrong receipt: models=%+v", got.Models)
	}
}

func TestReceiptConflictingPendingNotFoldedOnDisableHandoff(t *testing.T) {
	t.Run("conflict_only", func(t *testing.T) {
		// date-safe: fixed consecutive UTC days for persistence disable handoff checks.
		day1Time := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		day2Time := day1Time.AddDate(0, 0, 1)
		now := day1Time
		day1 := day1Time.Format(time.DateOnly)
		day2 := day2Time.Format(time.DateOnly)

		path := filepath.Join(t.TempDir(), "handoff-conflict.db")
		bolt, err := kvstore.OpenBoltStore(path)
		if err != nil {
			t.Fatal(err)
		}
		var active localStore = bolt
		r := newRecorder(options{
			useReceipts: true,
			now:         func() time.Time { return now },
			location:    time.UTC,
			store:       func() (localStore, error) { return active, nil },
		})
		r.changeStore(true, path, nil)

		first := testReceipt(day1, "first-model")
		r.admitReceipt(first, "")
		r.saveReceipts(t.Context())
		if got := receiptQuery(t, r, "all"); got.Totals.Requests != 1 || got.Totals.Valuations.Charged.Total.USD != 1 ||
			got.Recording.IntegrityError || got.Recording.PendingReceipts != 0 {
			t.Fatalf("day-1 ack: totals=%+v recording=%+v", got.Totals, got.Recording)
		}

		now = day2Time
		conflict := first
		conflict.Day = day2
		conflict.Model = "conflicting-model"
		r.admitReceipt(conflict, "")
		r.saveReceipts(t.Context())

		day2Before := receiptQuery(t, r, "today")
		if day2Before.Totals.Requests != 0 || day2Before.Totals.Valuations.Charged.Total.USD != 0 ||
			!day2Before.Recording.IntegrityError || !day2Before.Recording.Partial || day2Before.Recording.PendingReceipts != 1 {
			t.Fatalf("day-2 before disable: totals=%+v recording=%+v", day2Before.Totals, day2Before.Recording)
		}
		allBefore := receiptQuery(t, r, "all")
		if allBefore.Totals.Requests != 1 || allBefore.Totals.Valuations.Charged.Total.USD != 1 ||
			!allBefore.Recording.IntegrityError || !allBefore.Recording.Partial || allBefore.Recording.PendingReceipts != 1 {
			t.Fatalf("all-time before disable: totals=%+v recording=%+v", allBefore.Totals, allBefore.Recording)
		}

		// Pre-switch flush followed by ChangeStore(false, ...) handoff.
		r.saveReceipts(t.Context())
		r.changeStore(false, "", func() {
			_ = bolt.Close()
			active = nil
		})

		day2After := receiptQuery(t, r, "today")
		if day2After.Totals.Requests != 0 || day2After.Totals.Valuations.Charged.Total.USD != 0 || len(day2After.Models) != 0 ||
			day2After.Recording.Persistent || !day2After.Recording.IntegrityError || !day2After.Recording.Partial || day2After.Recording.PendingReceipts != 0 {
			t.Fatalf("day-2 after disable: totals=%+v models=%+v recording=%+v", day2After.Totals, day2After.Models, day2After.Recording)
		}
		allAfter := receiptQuery(t, r, "all")
		if allAfter.Totals.Requests != 0 || allAfter.Totals.Valuations.Charged.Total.USD != 0 || len(allAfter.Models) != 0 ||
			allAfter.Recording.Persistent || !allAfter.Recording.IntegrityError || !allAfter.Recording.Partial || allAfter.Recording.PendingReceipts != 0 {
			t.Fatalf("all-time after disable: totals=%+v models=%+v recording=%+v", allAfter.Totals, allAfter.Models, allAfter.Recording)
		}

		// Re-enabling Bolt preserves Bolt's durable integrity_error and excludes the conflicting model.
		reopened, err := kvstore.OpenBoltStore(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reopened.Close() })
		r.changeStore(true, path, func() { active = reopened })

		allReenabled := receiptQuery(t, r, "all")
		if allReenabled.Totals.Requests != 1 || allReenabled.Totals.Valuations.Charged.Total.USD != 1 ||
			len(allReenabled.Models) != 1 || allReenabled.Models[0].Model != "first-model" ||
			!allReenabled.Recording.Persistent || !allReenabled.Recording.IntegrityError || !allReenabled.Recording.Partial || allReenabled.Recording.PendingReceipts != 0 {
			t.Fatalf("all-time after re-enable: totals=%+v models=%+v recording=%+v", allReenabled.Totals, allReenabled.Models, allReenabled.Recording)
		}
		day2Reenabled := receiptQuery(t, r, "today")
		if day2Reenabled.Totals.Requests != 0 || day2Reenabled.Totals.Valuations.Charged.Total.USD != 0 || !day2Reenabled.Recording.IntegrityError {
			t.Fatalf("day-2 after re-enable: totals=%+v recording=%+v", day2Reenabled.Totals, day2Reenabled.Recording)
		}
	})

	t.Run("conflict_plus_valid_unwritten_pending", func(t *testing.T) {
		// date-safe: fixed consecutive UTC days for mixed conflict and valid handoff checks.
		day1Time := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
		day2Time := day1Time.AddDate(0, 0, 1)
		now := day1Time
		day1 := day1Time.Format(time.DateOnly)
		day2 := day2Time.Format(time.DateOnly)

		path := filepath.Join(t.TempDir(), "handoff-mixed.db")
		bolt, err := kvstore.OpenBoltStore(path)
		if err != nil {
			t.Fatal(err)
		}
		wrapper := &faultReceiptStore{BoltStore: bolt}
		var active localStore = wrapper
		r := newRecorder(options{
			useReceipts: true,
			now:         func() time.Time { return now },
			location:    time.UTC,
			store:       func() (localStore, error) { return active, nil },
		})
		r.changeStore(true, path, nil)

		first := testReceipt(day1, "first-model")
		r.admitReceipt(first, "")
		r.saveReceipts(t.Context())

		now = day2Time
		conflict := first
		conflict.Day = day2
		conflict.Model = "conflicting-model"
		r.admitReceipt(conflict, "")
		r.saveReceipts(t.Context())

		day2Before := receiptQuery(t, r, "today")
		if day2Before.Totals.Requests != 0 || day2Before.Totals.Valuations.Charged.Total.USD != 0 || !day2Before.Recording.IntegrityError {
			t.Fatalf("day-2 before valid pending: totals=%+v recording=%+v", day2Before.Totals, day2Before.Recording)
		}
		allBefore := receiptQuery(t, r, "all")
		if allBefore.Totals.Requests != 1 || allBefore.Totals.Valuations.Charged.Total.USD != 1 || !allBefore.Recording.IntegrityError {
			t.Fatalf("all-time before valid pending: totals=%+v recording=%+v", allBefore.Totals, allBefore.Recording)
		}

		// Stall Bolt writes, admit a distinct valid receipt plus a conflicting duplicate for its UUID.
		wrapper.failWrites = true
		validPending := testReceipt(day2, "valid-unwritten-model")
		r.admitReceipt(validPending, "")
		inMemoryConflict := validPending
		inMemoryConflict.Model = "in-memory-conflicting-model"
		r.admitReceipt(inMemoryConflict, "")

		// Pre-switch flush fails to persist validPending while conflict remains marked conflicting.
		r.saveReceipts(t.Context())
		r.changeStore(false, "", func() {
			_ = bolt.Close()
			active = nil
		})

		day2After := receiptQuery(t, r, "today")
		if day2After.Totals.Requests != 1 || day2After.Totals.Valuations.Charged.Total.USD != 1 ||
			len(day2After.Models) != 1 || day2After.Models[0].Model != "valid-unwritten-model" ||
			day2After.Recording.Persistent || !day2After.Recording.IntegrityError || !day2After.Recording.Partial || day2After.Recording.PendingReceipts != 0 {
			t.Fatalf("day-2 mixed handoff: totals=%+v models=%+v recording=%+v", day2After.Totals, day2After.Models, day2After.Recording)
		}
		allAfter := receiptQuery(t, r, "all")
		if allAfter.Totals.Requests != 1 || allAfter.Totals.Valuations.Charged.Total.USD != 1 ||
			len(allAfter.Models) != 1 || allAfter.Models[0].Model != "valid-unwritten-model" ||
			allAfter.Recording.Persistent || !allAfter.Recording.IntegrityError || !allAfter.Recording.Partial || allAfter.Recording.PendingReceipts != 0 {
			t.Fatalf("all-time mixed handoff: totals=%+v models=%+v recording=%+v", allAfter.Totals, allAfter.Models, allAfter.Recording)
		}
	})
}
