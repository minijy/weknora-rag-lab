package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestApplyMultimodalResolutionIsIdempotent(t *testing.T) {
	state := &types.KnowledgeParseArtifactState{
		Report: types.ParseQualityReport{
			Status: "partial", BlockCount: 4, CompletedBlocks: 2, UnresolvedBlocks: 2,
			CountsByKind: map[string]int{"text": 2, "image": 2},
			CountsByStatus: map[string]int{
				types.BlockStatusCompleted: 2,
				types.BlockStatusPending:   2,
			},
			Issues: []types.ParseIssue{
				{Code: "multimodal_required", BlockID: "image-1"},
				{Code: "multimodal_required", BlockID: "image-2"},
			},
		},
	}

	applyMultimodalResolution(state, 1, 5, 2)
	require.Equal(t, 3, state.Report.CompletedBlocks)
	require.Equal(t, 1, state.Report.UnresolvedBlocks)
	require.InDelta(t, 0.75, state.Report.Completeness, 0.001)
	require.Equal(t, 1, state.MultimodalResolvedBlocks)
	require.Equal(t, 5, state.FinalDocument.ChunkCount)

	// A duplicate post-process delivery sees the same resolved parent and must
	// not count it twice.
	applyMultimodalResolution(state, 1, 5, 2)
	require.Equal(t, 3, state.Report.CompletedBlocks)
	require.Equal(t, 1, state.Report.UnresolvedBlocks)

	applyMultimodalResolution(state, 2, 6, 3)
	require.Equal(t, "completed", state.Report.Status)
	require.Equal(t, 4, state.Report.CompletedBlocks)
	require.Zero(t, state.Report.UnresolvedBlocks)
	require.Empty(t, state.Report.Issues)
	require.Equal(t, "knowledge_chunks", state.FinalDocument.Representation)
}
