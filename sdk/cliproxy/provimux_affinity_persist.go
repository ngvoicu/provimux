package cliproxy

// Provimux layer: routing.session-affinity-persist (on whenever session affinity is on, unless set to
// false; provimuxAffinityPersistDefault).
// Session affinity's session cache is written when the process is told to stop (just before
// upstream's StopAutoRefresh, before the HTTP drain) and every 5 minutes, and put back once at the
// next start, before the server exists (sdk/cliproxy/auth/provimux_affinity_snapshot.go). Nothing
// here runs on a request. Design: .github/provimux/design/session-affinity-persist.md.
//
// On disk, named from the KV store's own path (so two stores never share them):
//   - <kv path>.affinity-key: "PMXAFFKEY2\n", 32 random bytes, and a 16-byte check value (an HMAC of
//     the bytes under themselves); made once, 0600, owned by the user running the gateway;
//   - <kv path>.affinity: "PMXAFF2\n", a nonce, then AES-256-GCM of the snapshot under the key.
//
// Ours means: it authenticates. A key file is ours only with exactly that format, length and check
// value; a snapshot only when it decrypts and authenticates under the key beside it. Anything else
// at those names, a damaged file of ours included, is never replaced, renamed over or removed;
// nothing is written or restored, and the state endpoint says so.
//
// One writer per store: the writer holds an exclusive lock on the key file for the life of its
// service (the kernel releases it when the process ends), and checks, just before the rename that
// publishes a snapshot, that it still holds it and was not cancelled (a stop that gave up).

import (
	"errors"
	"io/fs"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/home"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// provimuxAffinityPersistDefault is routing.session-affinity-persist when the configuration does not
// set it: on, by the owner's rule. It applies only where session affinity is on, outside Home mode
// and with the KV store enabled; false in the configuration turns it off.
const provimuxAffinityPersistDefault = true

const (
	provimuxAffinitySuffix    = ".affinity"
	provimuxAffinityKeySuffix = ".affinity-key"
	provimuxAffinityMagic     = "PMXAFF2\n"
	provimuxAffinityKeyMagic  = "PMXAFFKEY2\n"
	provimuxAffinityKeySize   = 32
	provimuxAffinityKeyCheck  = 16
	provimuxAffinityCheck     = 5 * time.Second
	provimuxAffinityPeriod    = 5 * time.Minute
)

// Reasons the state endpoint gives when the bindings are not being kept.
const (
	provimuxReasonAffinityOff  = "session-affinity-off"
	provimuxReasonHome         = "home-mode"
	provimuxReasonKVStoreOff   = "kv-store-off"
	provimuxReasonSwitchOff    = "switch-off"
	provimuxReasonForeignFile  = "foreign-file"
	provimuxReasonKeyPrivate   = "key-not-private"
	provimuxReasonNotWritable  = "directory-not-writable"
	provimuxReasonPathUnusable = "path-unusable"
	provimuxReasonInUse        = "in-use"
)

var (
	provimuxAffinityIntervalMu sync.RWMutex
	provimuxAffinityInterval   = provimuxAffinityPeriod
	// provimuxAffinityStopDeadline bounds what the stop adds to the exit on a stalled disk.
	provimuxAffinityStopDeadline = 1500 * time.Millisecond
	// provimuxAffinityStartDeadline bounds what the start's disk work adds to the start.
	provimuxAffinityStartDeadline = 1500 * time.Millisecond
	// provimuxAffinityBeforeRead, when set, runs before the start's disk work. For tests that stall
	// the disk.
	provimuxAffinityBeforeRead atomic.Pointer[func()]
	// provimuxAffinityBeforeWrite, when set, runs before each snapshot's temporary file is
	// written (SetProvimuxAffinityBeforeWrite). For tests.
	provimuxAffinityBeforeWrite atomic.Pointer[func()]
)

// SetProvimuxAffinitySnapshotInterval sets how often the bindings are written while running
// (default 5 minutes). For tests.
func SetProvimuxAffinitySnapshotInterval(interval time.Duration) {
	provimuxAffinityIntervalMu.Lock()
	defer provimuxAffinityIntervalMu.Unlock()
	if interval <= 0 {
		interval = provimuxAffinityPeriod
	}
	provimuxAffinityInterval = interval
}

// SetProvimuxAffinityStartDeadline sets the start's deadline (0: 1.5 s). For tests on a loaded machine, which are
// not about it.
func SetProvimuxAffinityStartDeadline(deadline time.Duration) {
	if deadline <= 0 {
		deadline = 1500 * time.Millisecond
	}
	provimuxAffinityStartDeadline = deadline
}

// SetProvimuxAffinityBeforeWrite runs hook before each snapshot write (nil: none). For tests that
// stall the disk.
func SetProvimuxAffinityBeforeWrite(hook func()) {
	if hook == nil {
		provimuxAffinityBeforeWrite.Store(nil)
		return
	}
	provimuxAffinityBeforeWrite.Store(&hook)
}

func provimuxAffinitySnapshotInterval() time.Duration {
	provimuxAffinityIntervalMu.RLock()
	defer provimuxAffinityIntervalMu.RUnlock()
	return provimuxAffinityInterval
}

// ProvimuxAffinityPersistStatus is what GET /v8/management/provimux/session-affinity-persist answers.
type ProvimuxAffinityPersistStatus struct {
	// Setting is routing.session-affinity-persist as it applies (the default when not set).
	Setting bool `json:"setting"`
	// Set reports whether the config file sets it.
	Set bool `json:"set"`
	// InEffect: bindings are being kept across restarts.
	InEffect bool `json:"in_effect"`
	// Reason when not in effect: session-affinity-off, home-mode, kv-store-off or switch-off (set to
	// false) (the configuration; our files are removed), or foreign-file, key-not-private,
	// directory-not-writable, path-unusable or in-use (nothing is written or removed).
	Reason string `json:"reason,omitempty"`
	// Detail says which file and why, for the file reasons.
	Detail string `json:"detail,omitempty"`
	// Snapshot and Key are the two files' paths.
	Snapshot string `json:"snapshot,omitempty"`
	Key      string `json:"key,omitempty"`
	// KeyNote: the key's mode was set back to 0600.
	KeyNote       string     `json:"key_note,omitempty"`
	LastWrittenAt *time.Time `json:"last_written_at,omitempty"`
	LastBindings  int        `json:"last_bindings"`
	// LeftOut counts bindings the last write left out because their account's identity was not
	// the same throughout, from their last use to the write.
	LeftOut int `json:"left_out_account_unverified"`
	// LeftOutNoIdentity counts bindings the last write left out because their account has no identity
	// Provimux can recognise after a restart (its account marker begins with "s.").
	LeftOutNoIdentity int                                `json:"left_out_no_account_identity"`
	LastError         string                             `json:"last_error,omitempty"`
	RestoredAtStart   *coreauth.ProvimuxAffinityRestored `json:"restored_at_start,omitempty"`
	StartNote         string                             `json:"start_note,omitempty"`
}

// provimuxAffinityIdentity is what an auth ID was seen to be during this run: a hash of its stable
// vendor identity ("" when it has none), since when it has been watched (zero: since the start),
// and whether it ever changed or could not be read.
type provimuxAffinityIdentity struct {
	identity string
	since    time.Time
	tainted  bool
}

// provimuxAffinityRuntime is one service's state. writeMu serializes disk work and is never held
// by a request or by a status read; statusMu is held only to copy the status.
type provimuxAffinityRuntime struct {
	writeMu    sync.Mutex
	identities map[string]provimuxAffinityIdentity // under writeMu
	lock       *os.File                            // the held lock on the key file; under writeMu
	lockPath   string                              // the key file lock holds; under writeMu
	warned     string                              // the blocked state last logged ("" when none); under writeMu
	verified   fs.FileInfo                         // the snapshot as last authenticated; under writeMu
	cancelled  atomic.Bool                         // a stop gave up: no write may land any more
	statusMu   sync.Mutex
	status     ProvimuxAffinityPersistStatus
	stop       chan struct{}
	done       chan struct{}
}

var provimuxAffinityRuntimes sync.Map // *Service -> *provimuxAffinityRuntime

func (s *Service) provimuxAffinityRuntime() *provimuxAffinityRuntime {
	value, _ := provimuxAffinityRuntimes.LoadOrStore(s, &provimuxAffinityRuntime{identities: map[string]provimuxAffinityIdentity{}})
	return value.(*provimuxAffinityRuntime)
}

func (rt *provimuxAffinityRuntime) currentStatus() ProvimuxAffinityPersistStatus {
	rt.statusMu.Lock()
	defer rt.statusMu.Unlock()
	return rt.status
}

func (rt *provimuxAffinityRuntime) update(change func(*ProvimuxAffinityPersistStatus)) {
	rt.statusMu.Lock()
	defer rt.statusMu.Unlock()
	change(&rt.status)
}

// provimuxAffinityMode says whether persistence applies under cfg, and why not.
func provimuxAffinityMode(cfg *config.Config) (setting, set, on bool, reason string) {
	return provimuxAffinityModeWith(cfg, provimuxAffinityPersistDefault)
}

// provimuxAffinityModeWith is provimuxAffinityMode with the default given (tests cover both).
func provimuxAffinityModeWith(cfg *config.Config, byDefault bool) (setting, set, on bool, reason string) {
	setting = byDefault
	if cfg != nil && cfg.Routing.SessionAffinityPersist != nil {
		set = true
		setting = *cfg.Routing.SessionAffinityPersist
	}
	switch {
	case cfg == nil || !cfg.Routing.SessionAffinity:
		return setting, set, false, provimuxReasonAffinityOff
	case cfg.Home.Enabled || home.Current() != nil:
		return setting, set, false, provimuxReasonHome
	case cfg.KVStore.Disabled:
		return setting, set, false, provimuxReasonKVStoreOff
	case !setting:
		return setting, set, false, provimuxReasonSwitchOff
	}
	return setting, set, true, ""
}

// provimuxAffinityPaths are the snapshot and the key, named from the KV store's own path.
func provimuxAffinityPaths(cfg *config.Config) (snapshot, key string, err error) {
	if cfg == nil {
		return "", "", errors.New("no config")
	}
	resolved, errResolve := kvstore.ResolvePath(cfg.EffectiveKVStorePath())
	if errResolve != nil {
		return "", "", errResolve
	}
	return resolved + provimuxAffinitySuffix, resolved + provimuxAffinityKeySuffix, nil
}
