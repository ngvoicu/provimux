package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProvimuxRetiredOnlyMyNamesRejected(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "direct_enabled",
			yaml: "models:\n  only-my-names:\n    enabled: true\n",
		},
		{
			name: "direct_disabled",
			yaml: "models:\n  only-my-names:\n    enabled: false\n",
		},
		{
			name: "null_value",
			yaml: "models:\n  only-my-names:\n",
		},
		{
			name: "both_old_and_new",
			yaml: "models:\n  only-my-names:\n    enabled: false\n  only-virtual-models:\n    enabled: true\n",
		},
		{
			name: "yaml_merge_under_models",
			yaml: "defaults: &d\n  only-my-names:\n    enabled: true\nmodels:\n  <<: *d\n",
		},
		{
			name: "yaml_merge_sequence_root",
			yaml: "a: &a\n  port: 8080\nb: &b\n  models:\n    only-my-names:\n      keep:\n        - opus\n<<: [*a, *b]\n",
		},
		{
			name: "yaml_alias_models",
			yaml: "shared: &m\n  only-my-names:\n    enabled: true\nmodels: *m\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseConfigBytes([]byte(tc.yaml)); err == nil {
				t.Fatalf("ParseConfigBytes accepted retired key")
			} else if !strings.Contains(err.Error(), "models.only-my-names") || !strings.Contains(err.Error(), "models.only-virtual-models") {
				t.Fatalf("unexpected error: %v", err)
			}

			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(path); err == nil {
				t.Fatalf("LoadConfig accepted retired key")
			} else if !strings.Contains(err.Error(), "models.only-virtual-models") {
				t.Fatalf("LoadConfig unexpected error: %v", err)
			}
			// Optional mode must also refuse the retired key (not fall back to standby).
			if _, err := LoadConfigOptional(path, true); err == nil {
				t.Fatalf("LoadConfigOptional accepted retired key")
			} else if !strings.Contains(err.Error(), "models.only-virtual-models") {
				t.Fatalf("LoadConfigOptional unexpected error: %v", err)
			}
			// Must not rewrite the file on disk.
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(after) != tc.yaml {
				t.Fatalf("file was modified on disk:\n%s", string(after))
			}
		})
	}
}

func TestProvimuxRetiredOnlyMyNamesAllowedCases(t *testing.T) {
	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "commented_old_key",
			yaml: "models:\n  # only-my-names:\n  #   enabled: true\n  live-lists: true\n",
		},
		{
			name: "new_key",
			yaml: "models:\n  only-virtual-models:\n    enabled: true\n    keep:\n      - claude-opus-5-5\n",
		},
		{
			name: "merged_models_overridden_by_explicit_models",
			yaml: "base: &b\n  models:\n    only-my-names:\n      enabled: true\n<<: *b\nmodels:\n  only-virtual-models:\n    enabled: true\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfigBytes([]byte(tc.yaml))
			if err != nil {
				t.Fatalf("ParseConfigBytes failed: %v", err)
			}
			if tc.name == "new_key" {
				if cfg.Models.OnlyVirtualModels == nil || !cfg.Models.OnlyVirtualModels.Enabled || len(cfg.Models.OnlyVirtualModels.Keep) != 1 || cfg.Models.OnlyVirtualModels.Keep[0] != "claude-opus-5-5" {
					t.Fatalf("unexpected OnlyVirtualModels: %+v", cfg.Models.OnlyVirtualModels)
				}
			}
		})
	}
}
