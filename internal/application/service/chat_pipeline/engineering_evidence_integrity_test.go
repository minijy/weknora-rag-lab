package chatpipeline

import (
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/agent/token"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"testing"
)

func TestEngineeringFrozenEvidenceLimits(t *testing.T) {
	root := os.Getenv("WEKNORA_ENGINEERING_FLOW_ROOT")
	if root == "" {
		t.Skip("explicit frozen engineering evidence")
	}
	paths, err := filepath.Glob(filepath.Join(root, "outputs/engineering-completion/flow/*.json"))
	require.NoError(t, err)
	require.Len(t, paths, 31)
	estimator, err := token.NewEstimator()
	require.NoError(t, err)
	rows := []map[string]any{}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		var row struct {
			ID         string
			Count      int                        `json:"candidate_count"`
			Sources    []types.EvaluationEvidence `json:"sources"`
			Generation string                     `json:"generation_evidence"`
		}
		require.NoError(t, json.Unmarshal(raw, &row))
		require.LessOrEqual(t, row.Count, 30)
		require.NotEmpty(t, row.Sources)
		require.LessOrEqual(t, len(row.Sources), 128)
		total := 0
		for _, s := range row.Sources {
			total += estimator.EstimateString(s.Text)
		}
		require.LessOrEqual(t, total, 32768, row.ID)
		rows = append(rows, map[string]any{"id": row.ID, "body_tokens": total, "sources": len(row.Sources), "candidates": row.Count})
	}
	flowSave(t, filepath.Join(root, "outputs/engineering-completion/evidence-costs.json"), rows)
}
