package chatpipeline

import (
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestContextBudgetUsesRankedHitRatherThanLeftmostMergedID(t *testing.T) {
	left := &types.SearchResult{ID: "left", Content: strings.Repeat("Optional earlier context. ", 40)}
	hit := &types.SearchResult{ID: "hit", Content: "The operative condition is age sixteen to eighteen."}
	later := &types.SearchResult{ID: "other", Content: "An independent exception from a second document."}
	group := &types.SearchResult{ID: left.ID, ContentRewritten: true, CitationSources: []*types.SearchResult{left, hit}}
	cm := &types.ChatManage{PipelineState: types.PipelineState{RerankResult: []*types.SearchResult{hit, later, left}, MergeResult: []*types.SearchResult{group, later}}}
	estimator, err := ragContextTokenizer()
	require.NoError(t, err)
	limit := estimator.EstimateString(hit.Content) + estimator.EstimateString(later.Content)
	budgetRAGContext(t.Context(), cm, limit, 20)
	require.Equal(t, []*types.SearchResult{hit, later}, expandCitationSources(cm.MergeResult))
	require.Len(t, group.CitationSources, 2, "source identities and bodies must not be rewritten")
}

func TestContextBudgetPassageLimitUsesTrueHitInsideMergedGroup(t *testing.T) {
	hit := &types.SearchResult{ID: "hit", Content: "First ranked evidence."}
	neighbour := &types.SearchResult{ID: "neighbour", Content: "Optional earlier context."}
	group := &types.SearchResult{ID: neighbour.ID, ContentRewritten: true, CitationSources: []*types.SearchResult{neighbour, hit}}
	cm := &types.ChatManage{PipelineState: types.PipelineState{RerankResult: []*types.SearchResult{hit, neighbour}, MergeResult: []*types.SearchResult{group}}}
	budgetRAGContext(t.Context(), cm, 4000, 1)
	require.Equal(t, []*types.SearchResult{hit}, expandCitationSources(cm.MergeResult))
}

func TestContextBudgetDoesNotRescueUnverifiedOrFilteredSources(t *testing.T) {
	stale := &types.SearchResult{ID: "stale", Content: "Old unverified bytes", ContentRewritten: true}
	filtered := &types.SearchResult{ID: "filtered", Content: "Outside retained groups"}
	valid := &types.SearchResult{ID: "valid", Content: "Verified current bytes"}
	cm := &types.ChatManage{PipelineState: types.PipelineState{RerankResult: []*types.SearchResult{stale, filtered, valid}, MergeResult: []*types.SearchResult{stale, valid}}}
	budgetRAGContext(t.Context(), cm, 4000, 20)
	require.Equal(t, []*types.SearchResult{valid}, expandCitationSources(cm.MergeResult))
}
