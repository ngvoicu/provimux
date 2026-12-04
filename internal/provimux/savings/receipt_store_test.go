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
