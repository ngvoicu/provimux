package cliproxy

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/virtualmodels"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// Provimux: models.only-virtual-models (only-virtual-models.md section 16). The service puts the rule of a config
// in force where the config is committed, and from the first config of a start, which is not committed.
// Registration never consults the rule: the rule is applied where names are read.

// provimuxVirtualModelsRuleOf is the rule of cfg: its alias rows, keep, the switch and Home mode.
func provimuxVirtualModelsRuleOf(cfg *config.Config) *virtualmodels.Rule {
	return config.ProvimuxVirtualModelsRule(cfg)
}

// provimuxSetVirtualModelsRule puts the rule of cfg in force for every list and request that follows.
func provimuxSetVirtualModelsRule(cfg *config.Config) {
	registry.SetProvimuxVirtualModelsRule(provimuxVirtualModelsRuleOf(cfg))
}
