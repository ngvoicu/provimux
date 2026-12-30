package savings

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	log "github.com/sirupsen/logrus"
)

const (
	maxPendingReceipts = 4096
	gapKey             = "provimux:savings:v2:coverage_gap"
	receiptIDPrefix    = "provimux:savings:v2:id:"
	integrityErrorKey  = "provimux:savings:v2:integrity_error"
	legacyDayPrefix    = keyPrefix + "day:"
)

type receiptIDAnchor struct {
	Day    string `json:"day"`
	SHA256 string `json:"sha256"`
}

func receiptPayloadSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

type receiptStore interface {
	ProvimuxRange(context.Context, string, string, string, func(string, []byte) bool) error
	KVCompareAndSwap(context.Context, string, []byte, bool, []byte, time.Duration) (bool, error)
}

// CoverageGap spans the first and last local day with a rejected submission.
type CoverageGap struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func (g CoverageGap) with(other CoverageGap) CoverageGap {
	if g.From == "" {
		return other
	}
	if other.From == "" {
		return g
	}
	return CoverageGap{From: min(g.From, other.From), To: max(g.To, other.To)}
}

type pendingReceipt struct {
	day         string
	scope       string
	data        []byte
	conflicting bool
}

type v2Recorder struct {
	// mu never covers Bolt I/O. Lock ordering is recorder.mu before v2.mu.
	mu         sync.Mutex
	configured bool
	persistent bool
	secret     []byte
	pending    map[string]*pendingReceipt
	memory     map[string]*dayRows
	rejected   uint64
	scope      string
	gaps       map[string]CoverageGap
	integrity  bool
	dropped    bool
}

func (r *recorder) fallbackUsage(ctx context.Context, record coreusage.Record) {
	if coreusage.HasExecutionObserver(ctx) {
		return
	}
	if record.RequestID == "" {
		record.RequestID = uuid.NewString()
	}
	at := record.RequestedAt
	if at.IsZero() {
		at = r.opts.now()
	}
	loc := r.location()
	local := at.In(loc)
	_, offset := local.Zone()
	record.Detail = coreusage.EnsureTokenBreakdownForProvider(record.Detail, record.Provider, record.ExecutorType)
	execution := coreusage.ExecutionRequestIDFromContext(ctx)
	primary := execution == "" || execution == record.RequestID
	request := executor.ProvimuxRequestID(ctx)
	if request == "" {
		request = record.RequestID
	}
	r.recordUsage(executor.ProvimuxSettledUsage{
		RequestID: request, AttemptID: execution, At: at, Day: local.Format(time.DateOnly), TZ: loc.String(), UTCOffset: offset,
		Primary: primary, Confirmed: primary && !record.Failed, Record: record,
	})
}

// RecordUsage admits a synchronously captured attempt once its disposition is known.
func RecordUsage(_ context.Context, answer executor.ProvimuxSettledUsage) {
	if started.Load() {
		defaultRecorder.recordUsage(answer)
	}
}

// RecordingLocation returns the zone used to record the dispatch's civil day.
func RecordingLocation() *time.Location { return defaultRecorder.location() }

func (r *recorder) recordUsage(answer executor.ProvimuxSettledUsage) {
	rec := makeReceipt(answer)
	if _, err := uuid.Parse(rec.ID); err != nil {
		return
	}
	r.admitReceipt(rec, answer.Record.APIKey)
}

func (r *recorder) admitReceipt(rec receipt, clientKey string) {
	v := r.v2
	v.mu.Lock()
	defer v.mu.Unlock()
	secret := r.secret
	if v.persistent {
		secret = v.secret
	}
	if len(secret) != 0 {
		rec.KeyID, rec.KeyTail = keyID(secret, clientKey), keyTail(clientKey)
	} else if clientKey != "" {
		rec.UnknownReasons = append(rec.UnknownReasons, "key_identity_unavailable")
	}
	if !v.persistent {
		r.foldMemoryLocked(rec)
		return
	}
	previous := v.pending[rec.ID]
	if previous == nil && len(v.pending) >= maxPendingReceipts {
		if v.rejected < math.MaxUint64 {
			v.rejected++
		}
		if v.gaps == nil {
			v.gaps = map[string]CoverageGap{}
		}
		v.gaps[v.scope] = v.gaps[v.scope].with(CoverageGap{From: rec.Day, To: rec.Day})
		return
	}
	data, err := json.Marshal(rec)
	if err != nil {
		log.Warn("savings: receipt could not be encoded")
		return
	}
	if previous != nil {
		if previous.scope != v.scope || !bytes.Equal(data, previous.data) {
			v.integrity = true
		}
		return
	}
	v.pending[rec.ID] = &pendingReceipt{day: rec.Day, scope: v.scope, data: data}
}

func (r *recorder) foldMemoryLocked(rec receipt) {
	v := r.v2
	rows := v.memory[rec.Day]
	if rows == nil {
		rows = newDayRows(rec.TZ, rec.UTCOffset)
		v.memory[rec.Day] = rows
	}
	rows.foldReceipt(rec)
	if len(v.memory) <= r.opts.maxMemoryDays {
		return
	}
	oldest := ""
	for day := range v.memory {
		oldest = minDay(oldest, day)
	}
	delete(v.memory, oldest)
	if !v.dropped {
		v.dropped = true
		log.Warnf("savings: memory history exceeded %d days; dropping the oldest day", r.opts.maxMemoryDays)
	}
}

func minDay(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return min(a, b)
	}
}

// ChangeStore serializes the configured Bolt switch with Savings flushes and
// queries. Admission keeps its existing mode until the switch commits.
func ChangeStore(persistent bool, path string, switchStore func()) {
	defaultRecorder.changeStore(persistent, path, switchStore)
}

func (r *recorder) changeStore(persistent bool, path string, switchStore func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if switchStore != nil {
		switchStore()
	}
	r.changeScopeLocked(persistent, path)
}

func (r *recorder) markPendingConflicting(id string, expectedData []byte) {
	v := r.v2
	v.mu.Lock()
	v.integrity = true
	if cur := v.pending[id]; cur != nil && !cur.conflicting && (expectedData == nil || bytes.Equal(cur.data, expectedData)) {
		cp := *cur
		cp.conflicting = true
		v.pending[id] = &cp
	}
	v.mu.Unlock()
}

func (r *recorder) changeScopeLocked(persistent bool, scope string) {
	v := r.v2
	var secret []byte
	if persistent {
		if store, err := r.opts.store(); err == nil && store != nil {
			if state, err := r.readState(context.Background(), store, true, ""); err == nil && state.metaOK && state.meta.V == 1 {
				secret = state.secret
			}
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if persistent != v.persistent {
		if persistent {
			clear(v.memory)
		} else {
			for _, pending := range v.pending {
				if pending.conflicting {
					v.integrity = true
					continue
				}
				var rec receipt
				if err := json.Unmarshal(pending.data, &rec); err == nil {
					r.foldMemoryLocked(rec)
				}
			}
			clear(v.pending)
		}
		r.lastSavedAt = time.Time{}
	}
	if v.scope != scope {
		r.lastSavedAt = time.Time{}
	}
	v.persistent, v.secret, v.configured, v.scope = persistent, secret, true, scope
}

func (r *recorder) saveReceipts(ctx context.Context) {
	v := r.v2
	r.mu.Lock()
	defer r.mu.Unlock()
	v.mu.Lock()
	persistent, scope, pending := v.persistent, v.scope, maps.Clone(v.pending)
	gap := v.gaps[scope]
	v.mu.Unlock()
	maps.DeleteFunc(pending, func(_ string, item *pendingReceipt) bool { return item.scope != scope })
	if !persistent || (len(pending) == 0 && gap.From == "") {
		return
	}
	store, err := r.opts.store()
	if err != nil || store == nil {
		return
	}
	state, err := r.readState(ctx, store, true, "")
	if err != nil || !state.metaOK || state.meta.V != 1 {
		r.failed(fmt.Errorf("v2 key metadata unavailable"))
		return
	}
	v.mu.Lock()
	v.secret = state.secret
	v.mu.Unlock()
	if gap.From != "" {
		if err := widenGap(ctx, store, gap); err != nil {
			r.failed(err)
			return
		}
		v.mu.Lock()
		if v.gaps[scope] == gap {
			delete(v.gaps, scope)
		}
		v.mu.Unlock()
	}
	markIntegrityError := func(id string, data []byte) error {
		r.markPendingConflicting(id, data)
		_, err := store.KVSetNX(ctx, integrityErrorKey, []byte("true"), 0)
		return err
	}
	allSaved := true
	for _, id := range slices.Sorted(maps.Keys(pending)) {
		item := pending[id]
		if item.conflicting {
			if err := markIntegrityError(id, item.data); err != nil {
				r.failed(err)
				return
			}
			allSaved = false
			continue
		}
		payloadHash := receiptPayloadSHA256(item.data)
		anchorKey := receiptIDPrefix + id
		anchorData, err := json.Marshal(receiptIDAnchor{Day: item.day, SHA256: payloadHash})
		if err != nil {
			r.failed(err)
			return
		}
		receiptKey := receiptPrefix + item.day + ":" + id

		anchorWritten, err := store.KVSetNX(ctx, anchorKey, anchorData, 0)
		if err != nil {
			r.failed(err)
			return
		}
		if anchorWritten {
			written, err := store.KVSetNX(ctx, receiptKey, item.data, 0)
			if err != nil {
				r.failed(err)
				return
			}
			if !written {
				value, found, err := store.KVGet(ctx, receiptKey)
				if err != nil || !found {
					r.failed(fmt.Errorf("read existing v2 receipt"))
					return
				}
				if !bytes.Equal(value, item.data) {
					if err := markIntegrityError(id, item.data); err != nil {
						r.failed(err)
						return
					}
					allSaved = false
					continue
				}
			}
		} else {
			rawAnchor, found, err := store.KVGet(ctx, anchorKey)
			if err != nil || !found {
				r.failed(fmt.Errorf("read existing v2 receipt anchor"))
				return
			}
			var anchor receiptIDAnchor
			if json.Unmarshal(rawAnchor, &anchor) != nil || anchor.Day == "" || anchor.SHA256 == "" {
				if err := markIntegrityError(id, item.data); err != nil {
					r.failed(err)
					return
				}
				allSaved = false
				continue
			}
			if _, dayErr := parseDay(anchor.Day); dayErr != nil || anchor.Day != item.day || anchor.SHA256 != payloadHash {
				if err := markIntegrityError(id, item.data); err != nil {
					r.failed(err)
					return
				}
				allSaved = false
				continue
			}
			existing, found, err := store.KVGet(ctx, receiptKey)
			if err != nil {
				r.failed(err)
				return
			}
			if !found {
				written, err := store.KVSetNX(ctx, receiptKey, item.data, 0)
				if err != nil {
					r.failed(err)
					return
				}
				if !written {
					existing, found, err = store.KVGet(ctx, receiptKey)
					if err != nil || !found {
						r.failed(fmt.Errorf("read existing v2 receipt"))
						return
					}
					if !bytes.Equal(existing, item.data) {
						if err := markIntegrityError(id, item.data); err != nil {
							r.failed(err)
							return
						}
						allSaved = false
						continue
					}
				}
			} else if !bytes.Equal(existing, item.data) {
				if err := markIntegrityError(id, item.data); err != nil {
					r.failed(err)
					return
				}
				allSaved = false
				continue
			}
		}
		v.mu.Lock()
		delete(v.pending, id)
		v.mu.Unlock()
		r.lastSavedAt = r.opts.now()
	}
	if allSaved {
		r.succeeded()
	}
}

func widenGap(ctx context.Context, store localStore, addition CoverageGap) error {
	local, ok := store.(receiptStore)
	if !ok {
		return fmt.Errorf("v2 coverage store has no CAS")
	}
	for {
		data, old, found, err := readGap(ctx, store)
		if err != nil {
			return err
		}
		next := old.with(addition)
		if next == old {
			return nil
		}
		updated, err := json.Marshal(next)
		if err != nil {
			return err
		}
		ok, err := local.KVCompareAndSwap(ctx, gapKey, data, found, updated, 0)
		if err != nil || ok {
			return err
		}
	}
}

func readGap(ctx context.Context, store localStore) ([]byte, CoverageGap, bool, error) {
	data, found, err := store.KVGet(ctx, gapKey)
	var gap CoverageGap
	if err != nil || !found {
		return data, gap, found, err
	}
	if json.Unmarshal(data, &gap) != nil || gap.From == "" || gap.From > gap.To {
		err = fmt.Errorf("invalid v2 coverage gap")
	}
	return data, gap, found, err
}
