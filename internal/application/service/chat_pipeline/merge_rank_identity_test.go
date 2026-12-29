package chatpipeline

import (
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestMergeDoesNotRewriteOriginalRankedHits(t *testing.T) {
	left := &types.SearchResult{ID: "earlier", KnowledgeID: "doc", ChunkType: "text", ChunkIndex: 0, Content: strings.Repeat("Earlier context. ", 25), Score: 0.2, Metadata: map[string]string{"model_score": "0.2"}}
	right := &types.SearchResult{ID: "matched", KnowledgeID: "doc", ChunkType: "text", ChunkIndex: 1, Content: strings.Repeat("Matched evidence. ", 25), Score: 0.9, Metadata: map[string]string{"model_score": "0.9"}}
	leftBefore, rightBefore := *left, *right
	cm := &types.ChatManage{}
	cm.Intent = types.IntentKBSearch
	cm.RerankResult = []*types.SearchResult{right, left}
	require.Nil(t, (&PluginMerge{}).OnEvent(t.Context(), types.CHUNK_MERGE, cm, func() *PluginError { return nil }))
	require.Equal(t, &leftBefore, left)
	require.Equal(t, &rightBefore, right)
	require.Equal(t, []*types.SearchResult{right, left}, cm.RerankResult)
	require.Len(t, cm.MergeResult, 1)
	require.NotSame(t, left, cm.MergeResult[0])
	require.Equal(t, left.ID, cm.MergeResult[0].ID, "representation retains document identity")
	require.Equal(t, right.Score, cm.MergeResult[0].Score)
	require.Contains(t, cm.MergeResult[0].Content, right.Content)
	cm.MergeResult[0].Metadata["changed"] = "context-only"
	require.NotContains(t, left.Metadata, "changed")
	require.NotContains(t, right.Metadata, "changed")
}
