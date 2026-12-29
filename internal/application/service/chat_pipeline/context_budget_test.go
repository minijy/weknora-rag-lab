package chatpipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOrdinaryContextLimitsFinalCitationSources(t *testing.T) {
	manage := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{Query: "这份材料说明了什么？",
			SummaryConfig: types.SummaryConfig{Prompt: "system", ContextTemplate: "{{contexts}}"}},
	}
	for i := 1; i <= 21; i++ {
		manage.MergeResult = append(manage.MergeResult, &types.SearchResult{
			ID: fmt.Sprintf("source-%d", i), KnowledgeID: "document", Content: fmt.Sprintf("唯一证据正文第 %d 段。", i),
		})
	}
	manage.EvaluationSample = &types.EvaluationSample{}
	plugin := &PluginIntoChatMessage{}
	err := plugin.OnEvent(t.Context(), types.INTO_CHAT_MESSAGE, manage, func() *PluginError { return nil })
	require.Nil(t, err)
	require.Len(t, manage.MergeResult, 20)
	require.Equal(t, types.RetrievalStageContextBudget, manage.Truncation.Stage)

	messages, registry := prepareMessagesWithModelContext(t.Context(), manage)
	require.NotContains(t, messages[len(messages)-1].Content, "唯一证据正文第 21 段。")
	require.Len(t, manage.EvaluationSample.Evidence, 20)
	require.Empty(t, registry.DecodeOutputText(`<ref id="chunk://21"/>`))
}

func TestOrdinaryContextBudgetCountsExpandedSourcesAndPreservesOrder(t *testing.T) {
	first := &types.SearchResult{ID: "first", Content: "先保留本段。"}
	child := &types.SearchResult{ID: "child", Content: strings.Repeat("证据内容。", 200)}
	group := &types.SearchResult{ID: "parent", Content: "short ranking body", CitationSources: []*types.SearchResult{first, child}}
	last := &types.SearchResult{ID: "last", Content: "This paragraph alone would fit."}
	manage := &types.ChatManage{PipelineState: types.PipelineState{MergeResult: []*types.SearchResult{first, group, last}}}

	budgetRAGContext(t.Context(), manage, 100, ragContextMaxPassages)
	require.Equal(t, []*types.SearchResult{first, last}, manage.MergeResult)
	require.Equal(t, 3, manage.Truncation.Candidates)
}

func TestContextBudgetOversizeExpansionKeepsRankedAnchorAndLaterEvidence(t *testing.T) {
	anchor := &types.SearchResult{ID: "anchor", KnowledgeID: "doc", Content: "The applicable condition is here."}
	oversized := &types.SearchResult{ID: "long", KnowledgeID: "doc", Content: strings.Repeat("long evidence ", 500)}
	group := &types.SearchResult{ID: anchor.ID, ContentRewritten: true, CitationSources: []*types.SearchResult{oversized, anchor}}
	later := &types.SearchResult{ID: "later", KnowledgeID: "other", Content: "另一份原件中的独立条件。"}
	manage := &types.ChatManage{PipelineState: types.PipelineState{MergeResult: []*types.SearchResult{group, later}}}
	budgetRAGContext(t.Context(), manage, 100, 20)
	require.Equal(t, []*types.SearchResult{anchor, later}, manage.MergeResult)
	require.Equal(t, []*types.SearchResult{anchor, later}, expandCitationSources(manage.MergeResult))
	require.Equal(t, types.RetrievalStageContextBudget, manage.Truncation.Stage)
}

func TestContextBudgetCountsUniqueAtomicSourcesAndDoesNotMutateBodies(t *testing.T) {
	var sources []*types.SearchResult
	for i := 0; i < 24; i++ {
		sources = append(sources, &types.SearchResult{ID: fmt.Sprintf("s%d", i), Content: "unchanged source"})
	}
	group := &types.SearchResult{ID: sources[23].ID, ContentRewritten: true, CitationSources: sources}
	manage := &types.ChatManage{PipelineState: types.PipelineState{MergeResult: []*types.SearchResult{group, sources[23]}}}
	budgetRAGContext(t.Context(), manage, 4000, 20)
	got := expandCitationSources(manage.MergeResult)
	require.Len(t, got, 20)
	require.Same(t, sources[23], got[0], "the ranked anchor must not lose to its neighbours")
	seen := map[string]bool{}
	for _, source := range got {
		require.False(t, seen[source.ID])
		seen[source.ID] = true
		require.Equal(t, "unchanged source", source.Content)
	}
	require.Len(t, group.CitationSources, 24)
}

func TestContextBudgetCannotInventEvidenceWhenEverySourceExceedsBudget(t *testing.T) {
	source := &types.SearchResult{ID: "large", Content: strings.Repeat("cannot be split ", 500)}
	manage := &types.ChatManage{PipelineState: types.PipelineState{MergeResult: []*types.SearchResult{source}}}
	budgetRAGContext(t.Context(), manage, 1, 20)
	require.Empty(t, manage.MergeResult)
	require.Equal(t, strings.Repeat("cannot be split ", 500), source.Content)
}
