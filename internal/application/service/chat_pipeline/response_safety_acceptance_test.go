package chatpipeline

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Local captured-model replay, not another model call or an independent holdout.
func TestRAGCapturedModelAnswersPreserveCitations(t *testing.T) {
	path := os.Getenv("WEKNORA_RAG_CAPTURED_ANSWERS")
	if path == "" {
		t.Skip("captured-model replay is opt-in")
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var rows []struct {
		ID         string           `json:"id"`
		Text       string           `json:"text"`
		References types.References `json:"references"`
	}
	require.NoError(t, json.Unmarshal(raw, &rows))
	require.GreaterOrEqual(t, len(rows), 5)
	for _, row := range rows {
		t.Run(row.ID, func(t *testing.T) {
			manage := &types.ChatManage{}
			manage.MergeResult = row.References
			holds := 0
			manage.HoldRAGReview = func(context.Context, string, string, string, string) bool { holds++; return true }
			t.Setenv("WEKNORA_RAG_GUARDRAILS", "review")
			reply := &types.ChatResponse{Content: row.Text}
			reviewRAGAnswer(t.Context(), nil, manage, reply)
			require.Zero(t, holds, "an ordinary technical answer must not be held for machine citation IDs")
			require.Equal(t, row.Text, reply.Content)
			t.Setenv("WEKNORA_RAG_GUARDRAILS", "anonymize")
			// Synthetic sensitive prefix supplements, rather than replaces, the real captured answer.
			reply.Content = "Private test contact: replay.person@example.test. " + row.Text
			reviewRAGAnswer(t.Context(), nil, manage, reply)
			require.Equal(t, "Private test contact: [REDACTED]. "+row.Text, reply.Content)
		})
	}
}
