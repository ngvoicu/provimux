package cliproxy

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/savings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func (s *Service) provimuxSavingsEntries() {
	if s.coreManager == nil {
		return
	}
	s.coreManager.SetProvimuxUsageHooks(&coreauth.ProvimuxUsageHooks{
		Catalog: func() *readings.Catalog {
			catalog, _ := s.ProvimuxReadings()
			return catalog
		},
		Location:    savings.RecordingLocation(),
		Publish:     savings.RecordUsage,
		BillingMode: executor.ClaudeAnswerBillingMode,
	})
}
