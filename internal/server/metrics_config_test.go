package server

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMetricsConfigKeys(t *testing.T) {
	home := tempHome(t)
	t.Setenv("KNOLL_HOME", home)
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics != "" || cfg.MetricsHistoryDays != 0 {
		t.Fatalf("defaults: metrics %q, %d days", cfg.Metrics, cfg.MetricsHistoryDays)
	}
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"metrics":"off","metrics_history_days":90}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfg, err = ConfigFromEnv(); err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics != "off" || cfg.MetricsHistoryDays != 90 {
		t.Fatalf("from config.json: metrics %q, %d days", cfg.Metrics, cfg.MetricsHistoryDays)
	}
	t.Setenv("KNOLL_METRICS", "on")
	t.Setenv("KNOLL_METRICS_HISTORY_DAYS", "30")
	if cfg, err = ConfigFromEnv(); err != nil {
		t.Fatal(err)
	}
	if cfg.Metrics != "on" || cfg.MetricsHistoryDays != 30 {
		t.Fatalf("from the environment: metrics %q, %d days", cfg.Metrics, cfg.MetricsHistoryDays)
	}
	for _, bad := range [][2]string{{"KNOLL_METRICS", "maybe"}, {"KNOLL_METRICS_HISTORY_DAYS", "-1"}, {"KNOLL_METRICS_HISTORY_DAYS", "9999"}} {
		t.Run(bad[0]+"="+bad[1], func(t *testing.T) {
			t.Setenv(bad[0], bad[1])
			if _, err := ConfigFromEnv(); err == nil {
				t.Fatalf("%s=%s accepted", bad[0], bad[1])
			}
		})
	}
	// Writing other keys keeps the metrics keys.
	if err := UpdateFileConfig(home, func(fc *FileConfig) error { fc.NodeName = "n"; return nil }); err != nil {
		t.Fatal(err)
	}
	fc, err := ReadFileConfig(home)
	if err != nil || fc.Metrics != "off" || fc.MetricsHistoryDays != 90 || fc.NodeName != "n" {
		t.Fatalf("config.json after an update: %+v %v", fc, err)
	}
}
