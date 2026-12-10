package snapshot

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	defaults := Config{
		Snapshots:     SnapshotConfig{MaxFileBytes: 1048576, BudgetBytes: 268435456, Exclude: []string{}, ExcludeDefaults: true},
		RetentionDays: 30, BackfillCommits: 20,
		Watch: WatchConfig{Enabled: true, Rescan: "30s", MaxWatches: 0},
	}
	for _, tt := range []struct {
		name, input, errorKey string
	}{
		{name: "missing"},
		{name: "empty object", input: "{}"},
		{"unknown root key", `{"typo":true}`, "typo"},
		{"unknown nested key", `{"watch":{"typo":true}}`, "typo"},
		{"negative size", `{"snapshots":{"max_file_bytes":-1}}`, "snapshots.max_file_bytes"},
		{"negative budget", `{"snapshots":{"budget_bytes":-1}}`, "snapshots.budget_bytes"},
		{"negative retention", `{"retention_days":-1}`, "retention_days"},
		{"negative backfill", `{"backfill_commits":-1}`, "backfill_commits"},
		{"negative watch limit", `{"watch":{"max_watches":-1}}`, "watch.max_watches"},
		{"bad duration", `{"watch":{"rescan":"30 seconds"}}`, "watch.rescan"},
		{"negative duration", `{"watch":{"rescan":"-1s"}}`, "watch.rescan"},
		{"trailing object", `{} {}`, "single JSON value"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadTestConfig(t, tt.input)
			if tt.errorKey != "" {
				if err == nil || !strings.Contains(err.Error(), tt.errorKey) {
					t.Fatalf("error = %v, want %q", err, tt.errorKey)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(cfg, defaults) {
				t.Fatalf("LoadConfig = (%+v, %v), want (%+v, nil)", cfg, err, defaults)
			}
		})
	}
}

func TestConfigPolicy(t *testing.T) {
	for _, tt := range []struct {
		name, input string
		envOutcome  Outcome
	}{
		{"extra excludes", `{"snapshots":{"exclude":["*.tmp"],"max_file_bytes":42}}`, Excluded},
		{"defaults disabled", `{"snapshots":{"exclude":["*.tmp"],"max_file_bytes":42,"exclude_defaults":false}}`, Stored},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := loadTestConfig(t, tt.input)
			if err != nil {
				t.Fatal(err)
			}
			p := cfg.Policy()
			if p.MaxFileBytes != 42 {
				t.Errorf("MaxFileBytes = %d, want 42", p.MaxFileBytes)
			}
			if got, _ := p.Classify("app/.env", 1, nil); got != tt.envOutcome {
				t.Errorf(".env classified as %q, want %q", got, tt.envOutcome)
			}
			if got, pattern := p.Classify("app/output.tmp", 1, nil); got != Excluded || pattern != "*.tmp" {
				t.Errorf("output.tmp classified as (%q, %q)", got, pattern)
			}
		})
	}
}

func loadTestConfig(t *testing.T, input string) (Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if input != "" {
		if err := os.WriteFile(path, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return LoadConfig(path)
}
