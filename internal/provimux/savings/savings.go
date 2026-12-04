// Package savings records daily usage totals and values them at list prices, for the console's
// Savings page. Design: .github/provimux/design/savings/.
package savings

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	log "github.com/sirupsen/logrus"
)

// pluginName is the usage plugin's name.
const pluginName = "provimux-savings"

// ErrStoreUnavailable: the local store is on and could not be read.
var ErrStoreUnavailable = errors.New("savings: store unavailable")

// localStore is the part of *kvstore.BoltStore Savings uses. Tests wrap a real one to block or fail.
type localStore interface {
	KVGet(ctx context.Context, key string) ([]byte, bool, error)
	KVSet(ctx context.Context, key string, value []byte, opts kvstore.KVSetOptions) (bool, error)
	KVSetNX(ctx context.Context, key string, value []byte, ttl time.Duration) (bool, error)
	KVMGet(ctx context.Context, keys ...string) ([][]byte, []bool, error)
}

// currentLocalStore returns kvstore.CurrentKVClient() when it is a *kvstore.BoltStore; nil when the
// local store is off or the client is Home's; an error when the local store cannot be opened.
// Savings never writes to Home's store (D15).
func currentLocalStore() (localStore, error) {
	client, _, errClient := kvstore.CurrentKVClient()
	if bolt, ok := client.(*kvstore.BoltStore); ok && bolt != nil {
		if errClient != nil {
			return nil, errClient
		}
		return bolt, nil
	}
	if client != nil {
		return nil, nil // Home's client
	}
	return nil, errClient
}

// options are what tests replace: the clock, the zone, the store, the prices, the interval.
type options struct {
	useReceipts bool
	now         func() time.Time
	location    *time.Location
	store       func() (localStore, error) // currentLocalStore
	// priceOf is modellists.PriceOf: an entry's price in effect at an instant, from the summaries Provimux holds.
	priceOf func(ref string, at time.Time) (modellists.PublishedPrice, bool)
	// priceChanges is modellists.PriceChanges: the instants an entry's price in effect changes at, and whether its
	// schedule is held, for the period an answer is priced in. nil: no entry's price states a change, and the schedule
	// is taken as held while a dataset is.
	priceChanges func(ref string) ([]time.Time, bool)
	// dataset is the providers.dev dataset the summaries are of, for the answer; "" when none is held.
	dataset func() (version string, generatedAt time.Time)
	// entryOf is the entry an answer named, read on its usage record's context (SetEntryOf); "" when none.
	entryOf func(ctx context.Context, record coreusage.Record) string
	// accountProvider is registry.ProvimuxClientProvider: the provider of the account (auth ID) a
	// record was served by; "" when unknown, and the executor's provider is kept.
	accountProvider func(authID string) string
	interval        time.Duration // 10 s
	flushTimeout    time.Duration // 2 s
	// maxMemoryDays bounds the days that hold deltas (the store off or failing): the oldest go first.
	maxMemoryDays int
}

func defaultOptions() options {
	return options{
		useReceipts:   true,
		now:           time.Now,
		location:      serverLocation(),
		store:         currentLocalStore,
		interval:      10 * time.Second,
		flushTimeout:  2 * time.Second,
		maxMemoryDays: 400,
	}
}

// serverLocation is the server's zone: $TZ when it is set and time.LoadLocation accepts it, so the
// answer can name it; else time.Local, named Local or UTC (01-recording.md section 6).
func serverLocation() *time.Location {
	if name, ok := os.LookupEnv("TZ"); ok && name != "" {
		if loc, errLoad := time.LoadLocation(name); errLoad == nil {
			return loc
		}
	}
	return time.Local
}

// recorder keeps, per day and combination, what was recorded since the last successful write of
// that day (01-recording.md section 5, "Deltas since the last save"). Memory never holds a day's
// totals or a copy of what the store holds: a round reads the day from the store in use, adds the
// deltas, writes the sum and only then forgets those deltas; a query reads the store and adds them.
type recorder struct {
	v2   *v2Recorder
	opts options

	// inMu guards incoming, and nothing else: HandleUsage holds it for a map update only.
	inMu     sync.Mutex
	incoming map[string]*deltaDay

	// mu guards the deltas and everything below, and is held for the whole of a save round and of a
	// query, store calls included, so a query never sees a write half done. HandleUsage never takes it.
	mu     sync.Mutex
	deltas map[string]*deltaDay
	// secret is the process's own: key ids while no store's meta is known (the store is off), and
	// the secret written as meta on a store that has none.
	secret []byte
	// What the answer says about the record itself.
	wroteOnce   bool
	lastWriteOK bool
	lastSavedAt time.Time
	failing     bool            // in a streak of failed store calls for the days: logged once per streak
	dropped     bool            // a day beyond maxMemoryDays was dropped: logged once
	logged      map[string]bool // keys whose value did not decode, logged once

	savers atomic.Int32
}

func newRecorder(opts options) *recorder {
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.store == nil {
		opts.store = func() (localStore, error) { return nil, nil }
	}
	if opts.priceOf == nil {
		opts.priceOf = func(string, time.Time) (modellists.PublishedPrice, bool) { return modellists.PublishedPrice{}, false }
	}
	if opts.dataset == nil {
		opts.dataset = func() (string, time.Time) { return "", time.Time{} }
	}
	if opts.entryOf == nil {
		opts.entryOf = func(context.Context, coreusage.Record) string { return "" }
	}
	if opts.accountProvider == nil {
		opts.accountProvider = func(string) string { return "" }
	}
	if opts.interval <= 0 {
		opts.interval = 10 * time.Second
	}
	if opts.flushTimeout <= 0 {
		opts.flushTimeout = 2 * time.Second
	}
	if opts.maxMemoryDays <= 0 {
		opts.maxMemoryDays = 400
	}
	secret := make([]byte, 32)
	if _, errRand := rand.Read(secret); errRand != nil {
		log.Errorf("savings: no random key secret: %v", errRand)
	}
	r := &recorder{opts: opts, incoming: map[string]*deltaDay{}, deltas: map[string]*deltaDay{}, secret: secret, logged: map[string]bool{}}
	if opts.useReceipts {
		r.v2 = &v2Recorder{pending: map[string]*pendingReceipt{}, memory: map[string]*dayRows{}}
	}
	return r
}

func (r *recorder) location() *time.Location {
	if r.opts.location != nil {
		return r.opts.location
	}
	return time.Local
}

var (
	startOnce       sync.Once
	started         atomic.Bool
	defaultRecorder = newRecorder(defaultOptions())
)

// Start registers the usage plugin "provimux-savings" and starts the saver. Idempotent.
// Called when the management routes are registered; before it, nothing is recorded.
func Start() {
	startOnce.Do(func() {
		r := defaultRecorder
		coreusage.RegisterNamedPlugin(pluginName, r)
		started.Store(true)
		r.savers.Add(1)
		go r.run(context.Background())
	})
}

// FlushNow writes the deltas of every day to the local store in use and returns when that is done,
// or after 2 seconds; what it could not write stays in memory for the next round. Safe to call at any time and more than once; a no-op before Start.
func FlushNow() {
	if !started.Load() {
		return
	}
	defaultRecorder.flush(context.Background())
}

func (r *recorder) flush(ctx context.Context) {
	if r.v2 != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.opts.flushTimeout)
		defer cancel()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.safeRound(ctx)
	}()
	timer := time.NewTimer(r.opts.flushTimeout)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		log.Warn("savings: flush did not finish in time")
	}
}

// run is the saver: a round every interval, for the life of the process.
func (r *recorder) run(ctx context.Context) {
	ticker := time.NewTicker(r.opts.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.safeRound(ctx)
		}
	}
}

func (r *recorder) safeRound(ctx context.Context) {
	defer func() {
		if recovered := recover(); recovered != nil {
			log.Errorf("savings: saver panic recovered: %v", recovered)
		}
	}()
	if r.v2 != nil {
		r.saveReceipts(ctx)
		return
	}
	r.saveRound(ctx)
}

// RecordForTest hands a record to the started recorder as the usage manager would. For tests of
// other packages whose default usage manager an earlier test has stopped. A no-op before Start.
func RecordForTest(ctx context.Context, record coreusage.Record) {
	if started.Load() {
		defaultRecorder.HandleUsage(ctx, record)
	}
}
