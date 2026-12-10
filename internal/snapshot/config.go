package snapshot

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"
)

type Config struct {
	Snapshots       SnapshotConfig `json:"snapshots"`
	RetentionDays   int            `json:"retention_days"`
	BackfillCommits int            `json:"backfill_commits"`
	Watch           WatchConfig    `json:"watch"`
}

type SnapshotConfig struct {
	MaxFileBytes    int64    `json:"max_file_bytes"`
	BudgetBytes     int64    `json:"budget_bytes"`
	Exclude         []string `json:"exclude"`
	ExcludeDefaults bool     `json:"exclude_defaults"`
}

type WatchConfig struct {
	Enabled    bool   `json:"enabled"`
	Rescan     string `json:"rescan"`
	MaxWatches int    `json:"max_watches"`
}

// Defaults is the configuration used when no config file exists.
func Defaults() Config {
	return Config{
		Snapshots: SnapshotConfig{
			MaxFileBytes: 1048576, BudgetBytes: 268435456,
			Exclude: []string{}, ExcludeDefaults: true,
		},
		RetentionDays: 30, BackfillCommits: 20,
		Watch: WatchConfig{Enabled: true, Rescan: "30s"},
	}
}

func LoadConfig(path string) (Config, error) {
	cfg := Defaults()
	file, err := os.Open(path)
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return Config{}, err
	}
	defer file.Close()

	decoder := json.NewDecoder(file)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cfg); err != nil {
		return Config{}, err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		if err != nil {
			return Config{}, err
		}
		return Config{}, fmt.Errorf("config must contain a single JSON value")
	}

	for _, field := range []struct {
		key   string
		value int64
	}{
		{"snapshots.max_file_bytes", cfg.Snapshots.MaxFileBytes},
		{"snapshots.budget_bytes", cfg.Snapshots.BudgetBytes},
		{"retention_days", int64(cfg.RetentionDays)},
		{"backfill_commits", int64(cfg.BackfillCommits)},
		{"watch.max_watches", int64(cfg.Watch.MaxWatches)},
	} {
		if field.value < 0 {
			return Config{}, fmt.Errorf("%s must be nonnegative", field.key)
		}
	}
	rescan, err := time.ParseDuration(cfg.Watch.Rescan)
	if err != nil {
		return Config{}, fmt.Errorf("watch.rescan: %w", err)
	}
	if rescan < 0 {
		return Config{}, fmt.Errorf("watch.rescan must be nonnegative")
	}
	return cfg, nil
}

func (c Config) Policy() Policy {
	p := Policy{MaxFileBytes: c.Snapshots.MaxFileBytes}
	if c.Snapshots.ExcludeDefaults {
		p.Exclude = append(p.Exclude, DefaultExclude...)
	}
	p.Exclude = append(p.Exclude, c.Snapshots.Exclude...)
	return p
}
