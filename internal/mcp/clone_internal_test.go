package mcp

import (
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A node without a runtime names no engine: the error must not ask for runtime "".
func TestCloneBlockedEngineNotReady(t *testing.T) {
	err := cloneBlocked(&model.Den{Name: "dev"}, &model.NodeSummary{ID: "n2", Name: "work"},
		[]model.CloneProblem{{Code: model.CloneProblemEngineNotReady, Message: "No runtime on this node."}})
	if got := err.Error(); !strings.Contains(got, `Call prepare_node with node "n2", then clone_den again`) {
		t.Fatalf("no engine: %s", got)
	}
}
