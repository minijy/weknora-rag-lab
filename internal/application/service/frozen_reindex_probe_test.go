package service

import (
	"context"
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"os"
	"path/filepath"
	"testing"
)

// Workspace-only stage driver; not part of the source patch or production path.
func TestFrozenReindexFusionProbe(t *testing.T) {
	root := os.Getenv("WEKNORA_FROZEN_REINDEX_OUTPUT")
	if root == "" {
		t.Skip("isolated fixture driver")
	}
	for _, mode := range []string{"baseline", "candidate"} {
		raw, e := os.ReadFile(filepath.Join(root, mode+"-channels.json"))
		require.NoError(t, e)
		var cases []struct {
			ID       string                  `json:"id"`
			Question string                  `json:"question"`
			Channels []*types.RetrieveResult `json:"channels"`
		}
		require.NoError(t, json.Unmarshal(raw, &cases))
		output := []any{}
		for _, c := range cases {
			vl, kl := classifyRetrievalResults(context.Background(), c.Channels)
			vr, kr := bestRanks(vl), bestRanks(kl)
			hits := fuseOrDeduplicate(context.Background(), vl, kl, &types.RetrievalConfig{RRFK: 60, RRFVectorWeight: 0.7, RRFKeywordWeight: 0.3})
			output = append(output, map[string]any{"id": c.ID, "question": c.Question, "vector_ranks": vr, "keyword_ranks": kr, "ranked": hits, "top30": hits[:min(len(hits), 30)]})
		}
		b, e := json.MarshalIndent(output, "", "  ")
		require.NoError(t, e)
		require.NoError(t, os.WriteFile(filepath.Join(root, mode+"-fused.json"), b, 0600))
	}
}
