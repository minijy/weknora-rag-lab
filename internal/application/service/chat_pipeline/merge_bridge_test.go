package chatpipeline

import (
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestSingleGapRequiresCurrentEnabledReciprocalNeighbors(t *testing.T) {
	left := &types.Chunk{ID: "left", KnowledgeID: "doc", ChunkIndex: 0, ChunkType: types.ChunkTypeText, IsEnabled: true, Content: strings.Repeat("left ", 100), NextChunkID: "gap"}
	right := &types.Chunk{ID: "right", KnowledgeID: "doc", ChunkIndex: 2, ChunkType: types.ChunkTypeText, IsEnabled: true, Content: strings.Repeat("right ", 100), PreChunkID: "gap"}
	gap := &types.Chunk{ID: "gap", KnowledgeID: "doc", ChunkIndex: 1, ChunkType: types.ChunkTypeText, IsEnabled: true, Content: "a necessary condition", PreChunkID: "left", NextChunkID: "right"}
	repo := &expandChunkRepo{chunks: map[string]*types.Chunk{"left": left, "gap": gap, "right": right}}
	plugin := &PluginMerge{chunkRepo: repo}
	hits := []*types.SearchResult{{ID: left.ID, KnowledgeID: "doc", ChunkType: types.ChunkTypeText, Content: left.Content, Score: .9}, {ID: right.ID, KnowledgeID: "doc", ChunkType: types.ChunkTypeText, Content: right.Content, Score: .7}}
	got := plugin.fillSingleChunkGaps(t.Context(), hits)
	require.Len(t, got, 3)
	require.Equal(t, "gap", got[2].ID)
	require.Equal(t, .7, got[2].Score)
	require.Len(t, hits, 2)
	gap.IsEnabled = false
	require.Len(t, plugin.fillSingleChunkGaps(t.Context(), hits), 2)
	gap.IsEnabled = true
	gap.KnowledgeID = "foreign"
	require.Len(t, plugin.fillSingleChunkGaps(t.Context(), hits), 2)
	gap.KnowledgeID = "doc"
	gap.PreChunkID = "other"
	require.Len(t, plugin.fillSingleChunkGaps(t.Context(), hits), 2)
	gap.PreChunkID = "left"
	left.ContentRevision = 1
	require.Len(t, plugin.fillSingleChunkGaps(t.Context(), hits), 2)
	left.ContentRevision = 0
	left.ParentChunkID = "another section"
	require.Len(t, plugin.fillSingleChunkGaps(t.Context(), hits), 2)
}
