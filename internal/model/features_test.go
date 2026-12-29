package model

import (
	"slices"
	"testing"
)

func TestInferFeatures(t *testing.T) {
	tests := []struct {
		version  string
		reported []string
		want     []string
	}{
		{"0.2.1", nil, []string{}},
		{"v0.2.0", nil, []string{}},
		{"0.2.2", nil, []string{FeatureImages, FeatureJobs, FeaturePrepare}},
		{"v0.2.2-3-gabcdef0", nil, []string{FeatureImages, FeatureJobs, FeaturePrepare}},
		{"dev", nil, []string{FeatureImages, FeatureJobs, FeaturePrepare}},
		{"", nil, []string{FeatureImages, FeatureJobs, FeaturePrepare}},
		{"0.2.3", nil, []string{FeatureFS, FeatureImages, FeatureJobs, FeaturePorts, FeaturePrepare, FeatureUpgrade}},
		{"0.2.4", nil, []string{FeatureFS, FeatureImages, FeatureJobs, FeaturePorts, FeaturePrepare, FeatureRecord, FeatureSecrets, FeatureTyping, FeatureUpgrade}},
		{"0.2.5", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureSecretUse || f == FeatureMetrics || f == FeatureMotion || f == FeatureActivity || f == FeatureUDP || f == FeatureEntrances ||
				f == FeatureUpgradeCask || f == FeatureEngineGVisor || f == FeatureRootHelper || f == FeatureClone || f == FeatureDeleteOnStop || f == FeatureDenArchive ||
				f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.2.12", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureMetrics || f == FeatureMotion || f == FeatureActivity || f == FeatureUDP || f == FeatureEntrances || f == FeatureUpgradeCask ||
				f == FeatureEngineGVisor || f == FeatureRootHelper || f == FeatureClone || f == FeatureDeleteOnStop || f == FeatureDenArchive || f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.2.15", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureUDP || f == FeatureEntrances || f == FeatureUpgradeCask || f == FeatureEngineGVisor || f == FeatureRootHelper ||
				f == FeatureClone || f == FeatureDeleteOnStop || f == FeatureDenArchive || f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.2.21", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureUpgradeCask || f == FeatureEngineGVisor || f == FeatureRootHelper || f == FeatureClone || f == FeatureDeleteOnStop ||
				f == FeatureDenArchive || f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.2.24", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureRootHelper || f == FeatureClone || f == FeatureDeleteOnStop || f == FeatureDenArchive || f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.2.25", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureClone || f == FeatureDeleteOnStop || f == FeatureDenArchive || f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.2.28", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureClone || f == FeatureDeleteOnStop || f == FeatureDenArchive || f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.2.29", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureDenArchive || f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.3.1", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool {
			return f == FeatureHumanInput || f == FeatureUpdateWaits || f == FeatureDenForget || f == FeatureAudio || f == FeatureMicrophone
		})},
		{"0.3.3", nil, slices.DeleteFunc(NodeFeatures(), func(f string) bool { return f == FeatureAudio || f == FeatureMicrophone })},
		{"0.3.4", nil, NodeFeatures()},
		{"1.0.0", nil, NodeFeatures()},
		// A reported list wins over the version, also an empty one.
		{"0.2.1", []string{FeatureJobs}, []string{FeatureJobs}},
		{"9.9.9", []string{}, []string{}},
	}
	for _, tt := range tests {
		if got := InferFeatures(tt.version, tt.reported, NodeFeatureSince); !slices.Equal(got, tt.want) {
			t.Errorf("InferFeatures(%q, %v) = %v, want %v", tt.version, tt.reported, got, tt.want)
		}
	}
	if HasFeature("0.2.1", nil, FeaturePrepare) || !HasFeature("0.2.2", nil, FeaturePrepare) || HasFeature("0.2.2", nil, FeatureUpgrade) ||
		HasFeature("0.2.2", nil, FeaturePorts) || !HasFeature("0.2.3", nil, FeaturePorts) ||
		HasFeature("0.2.2", nil, FeatureFS) || !HasFeature("0.2.3", nil, FeatureFS) ||
		HasFeature("0.2.3", nil, FeatureRecord) || !HasFeature("0.2.4", nil, FeatureRecord) {
		t.Error("HasFeature disagrees with the versions")
	}
	if got := InferFeatures("0.2.2", nil, RelayFeatureSince); len(got) != 0 {
		t.Errorf("relay 0.2.2 features = %v", got)
	}
	if got := InferFeatures("0.2.3", nil, RelayFeatureSince); !slices.Equal(got, []string{RelayFeatureUpgrade}) {
		t.Errorf("relay 0.2.3 features = %v", got)
	}
	if got := InferFeatures("0.2.4", nil, RelayFeatureSince); !slices.Equal(got, []string{RelayFeatureManage, RelayFeatureSecrets, RelayFeatureUpgrade}) {
		t.Errorf("relay 0.2.4 features = %v", got)
	}
	if !HasFeature("0.2.29", nil, FeatureClone) || HasFeature("0.2.28", nil, FeatureClone) {
		t.Error("node feature clone is not 0.2.29")
	}
	if relay := InferFeatures("0.2.29", nil, RelayFeatureSince); !slices.Contains(relay, RelayFeatureClone) ||
		slices.Contains(InferFeatures("0.2.28", nil, RelayFeatureSince), RelayFeatureClone) {
		t.Errorf("relay feature clone is not 0.2.29: %v", relay)
	}
	for _, f := range []string{RelayFeatureAudio, RelayFeatureMicrophone} {
		if !slices.Contains(InferFeatures("0.3.4", nil, RelayFeatureSince), f) || slices.Contains(InferFeatures("0.3.3", nil, RelayFeatureSince), f) {
			t.Errorf("relay feature %s is not 0.3.4", f)
		}
	}
}

func TestFeatureForPath(t *testing.T) {
	for path, want := range map[string]string{
		"/api/v1/prepare":                  FeaturePrepare,
		"/api/v1/jobs/job_1/retry":         FeatureJobs,
		"/api/v1/images?engine=x":          FeatureImages,
		"/api/v1/upgrade":                  FeatureUpgrade,
		"/api/v1/upgrade/files/x":          FeatureUpgradeFiles,
		"/api/v1/upgrade/token":            FeatureUpgrade,
		"/api/v1/upgrade/now":              FeatureUpgrade,
		"/api/v1/node":                     "",
		"/api/v1/metrics/current":          FeatureMetrics,
		"/api/v1/metrics/dens/b1":          FeatureMetrics,
		"/api/v1/dens":                     "",
		"/api/v1/dens/b1/files":            "",
		"/api/v1/dens/b1/unknown":          "",
		"/api/v1/dens/b1/restart":          FeatureDeleteOnStop,
		"/api/v1/dens/b1/ports/8080":       FeaturePorts,
		"/api/v1/dens/b1/ports/53/udp":     FeatureUDP,
		"/api/v1/dens/b1/ports/53/tunnel":  FeaturePorts,
		"/api/v1/dens/b1/listening":        FeaturePorts,
		"/api/v1/dens/b1/fs/list":          FeatureFS,
		"/api/v1/dens/b1/recordings":       FeatureRecord,
		"/api/v1/dens/b1/record/x":         FeatureRecord,
		"/api/v1/record/folders":           FeatureRecord,
		"/api/v1/dens/b1/screenshot":       "",
		"/api/v1/dens/b1/secrets":          FeatureSecrets,
		"/api/v1/dens/b1/secrets/use":      FeatureSecretUse,
		"/api/v1/dens/b1/clone":            FeatureClone,
		"/api/v1/dens/b1/clone/source":     FeatureClone,
		"/api/v1/dens/b1/audio/speaker":    FeatureAudio,
		"/api/v1/dens/b1/audio/microphone": FeatureMicrophone,
		"/api/v1/clones":                   FeatureClone,
		"/api/v1/clones/check":             FeatureClone,
		"/api/v1/clones/c1/sections/home":  FeatureClone,
	} {
		if got := FeatureForPath(path); got != want {
			t.Errorf("FeatureForPath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestCopyInfoInfersFeatures(t *testing.T) {
	var s NodeSummary
	s.CopyInfo(NodeInfo{Version: "0.2.1"})
	if s.Version != "0.2.1" || s.APIFeatures == nil || len(s.APIFeatures) != 0 {
		t.Fatalf("old node summary %+v", s)
	}
	s.CopyInfo(NodeInfo{Version: "0.2.3", APIFeatures: []string{FeatureUpgrade}, Update: &UpdateStatus{Latest: "0.2.4"}})
	if !slices.Equal(s.APIFeatures, []string{FeatureUpgrade}) || s.Update == nil || s.Update.Latest != "0.2.4" {
		t.Fatalf("new node summary %+v", s)
	}
}
