package cliproxy

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/cache"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/home"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/savings"
	log "github.com/sirupsen/logrus"
)

func (s *Service) applyKVStoreConfig(cfg *config.Config) error {
	cache.SetThoughtSignatureTTL(cfg.EffectiveThoughtSignatureTTL())
	if s == nil {
		if errShutdown := kvstore.ShutdownLocal(); errShutdown != nil {
			log.Errorf("failed to shutdown local kv store: %v", errShutdown)
			return errShutdown
		}
		return nil
	}
	s.kvStoreManaged.Store(true)
	provimuxFlushSavings()
	provimuxAnsweredPlace(cfg)
	defer provimuxLoadAnsweredKey(cfg) // Provimux: the markers' key, read once the store is configured (answered-by.md 2.2)
	persistent := cfg != nil && !cfg.Home.Enabled && home.Current() == nil && !cfg.KVStore.Disabled
	var path string
	if persistent {
		path = cfg.EffectiveKVStorePath()
	}
	var err error
	savings.ChangeStore(persistent, path, func() {
		if persistent {
			err = kvstore.ConfigureLocal(
				true,
				path,
				kvstore.WithSyncMode(cfg.EffectiveKVStoreSyncMode()),
				kvstore.WithSyncInterval(cfg.EffectiveKVStoreSyncInterval()),
				kvstore.WithTTLRefreshThreshold(cfg.EffectiveKVStoreTTLRefreshThreshold()),
			)
		} else if errShutdown := kvstore.ShutdownLocal(); errShutdown != nil {
			log.Errorf("failed to shutdown local kv store: %v", errShutdown)
			err = errShutdown
		}
	})
	return err
}

func (s *Service) shutdownKVStore() error {
	if s == nil {
		return nil
	}
	s.kvStoreManaged.Store(false)
	provimuxFlushSavings()
	provimuxCloseAnswered()
	var err error
	savings.ChangeStore(false, "", func() { err = kvstore.ShutdownLocal() })
	return err
}
