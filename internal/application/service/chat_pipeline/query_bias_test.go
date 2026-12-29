package chatpipeline

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type biasTestChat struct {
	openStreamChat
	response *types.ChatResponse
	err      error
	calls    int
	messages []chat.Message
	opts     *chat.ChatOptions
}

func (m *biasTestChat) Chat(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (*types.ChatResponse, error) {
	m.calls++
	m.messages = messages
	m.opts = opts
	if _, ok := ctx.Deadline(); !ok && opts.MaxCompletionTokens == 32 {
		return nil, errors.New("missing classifier deadline")
	}
	return m.response, m.err
}
func biasContext(enabled bool) context.Context {
	return context.WithValue(context.Background(), types.TenantInfoContextKey, &types.Tenant{RetrievalConfig: &types.RetrievalConfig{QueryBiasEnabled: enabled, RRFVectorWeight: .7, RRFKeywordWeight: .3}})
}
func TestQueryBiasSwitchOffDoesNotCallModel(t *testing.T) {
	p := &PluginQueryUnderstand{}
	cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{Query: "original"}, PipelineState: types.PipelineState{QueryBias: &types.QueryBiasDiagnostics{Status: "applied", Bias: types.QueryBiasKeyword}}}
	require.Nil(t, p.OnEvent(biasContext(false), types.QUERY_UNDERSTAND, cm, func() *PluginError { return nil }))
	require.Equal(t, "original", cm.RewriteQuery)
	require.Nil(t, cm.QueryBias)
}
func TestQueryBiasOnceAndSafeFallback(t *testing.T) {
	for _, tc := range []struct {
		name, content, finish string
		err                   error
		applied               bool
	}{
		{name: "keyword", content: `{"retrieval_bias":"keyword"}`, finish: "stop", applied: true},
		{name: "semantic", content: `{"retrieval_bias":"semantic"}`, finish: "stop", applied: true},
		{name: "balanced", content: `{"retrieval_bias":"balanced"}`, finish: "stop", applied: true},
		{name: "unknown", content: `{"retrieval_bias":"drop_vector"}`, finish: "stop"},
		{name: "truncated", content: `{"retrieval_bias":"keyword"}`, finish: "length"},
		{name: "malformed", content: `{"retrieval_bias":`},
		{name: "numeric weights", content: `{"vector_weight":0,"keyword_weight":100}`, finish: "stop"},
		{name: "api error", err: errors.New("unavailable")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &biasTestChat{response: &types.ChatResponse{Content: tc.content, FinishReason: tc.finish}, err: tc.err}
			p := &PluginQueryUnderstand{modelService: &stubModelService{model: model}}
			cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{Query: "Which clause applies to identifier X-21?", ChatModelID: "same-model", EmbeddingTopK: 30, RerankTopK: 30}, PipelineState: types.PipelineState{Intent: types.IntentKBSearch}}
			require.Nil(t, p.OnEvent(biasContext(true), types.QUERY_UNDERSTAND, cm, func() *PluginError { return nil }))
			require.Equal(t, 1, model.calls)
			require.Equal(t, 32, model.opts.MaxCompletionTokens)
			require.Len(t, model.messages, 2)
			require.Contains(t, model.messages[1].Content, cm.Query)
			require.Equal(t, cm.Query, cm.RewriteQuery)
			require.Equal(t, types.IntentKBSearch, cm.Intent)
			require.Equal(t, 30, cm.EmbeddingTopK)
			require.Equal(t, 30, cm.RerankTopK)
			require.False(t, cm.DisableVectorMatch)
			require.False(t, cm.DisableKeywordsMatch)
			require.Equal(t, tc.applied, cm.QueryBias.Status == "applied")
			if tc.applied {
				require.Positive(t, cm.QueryBias.VectorWeight)
				require.Positive(t, cm.QueryBias.KeywordWeight)
			}
		})
	}
}
func TestQueryBiasSharesOneCallWithExistingRewrite(t *testing.T) {
	model := &biasTestChat{response: &types.ChatResponse{Content: `{"rewrite_query":"existing rewrite","intent":"kb_search","retrieval_bias":"semantic"}`, FinishReason: "stop"}}
	p := &PluginQueryUnderstand{modelService: &stubModelService{model: model}, config: &config.Config{Conversation: &config.ConversationConfig{}}}
	cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{Query: "original", EnableRewrite: true, ChatModelID: "same-model"}}
	require.Nil(t, p.OnEvent(biasContext(true), types.QUERY_UNDERSTAND, cm, func() *PluginError { return nil }))
	require.Equal(t, 1, model.calls)
	require.Equal(t, "existing rewrite", cm.RewriteQuery)
	require.Equal(t, types.QueryBiasSemantic, cm.QueryBias.Bias)
	require.True(t, strings.Contains(model.messages[0].Content, "SAME JSON"))
}

type biasSearchService struct {
	partialSearchKnowledgeBaseService
	params                      types.SearchParams
	vectorWeight, keywordWeight float64
}

func (s *biasSearchService) HybridSearch(ctx context.Context, _ string, params types.SearchParams) ([]*types.SearchResult, error) {
	s.params = params
	s.vectorWeight, s.keywordWeight = types.RRFConfigForQuery(ctx, &types.RetrievalConfig{RRFVectorWeight: .7, RRFKeywordWeight: .3}).GetEffectiveRRFWeights()
	return []*types.SearchResult{{ID: "hit", KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: "stored evidence"}}, nil
}
func TestQueryBiasFlowsThroughParallelSearchWithoutQueryOrBudgetChanges(t *testing.T) {
	model := &biasTestChat{response: &types.ChatResponse{Content: `{"retrieval_bias":"keyword"}`, FinishReason: "stop"}}
	cm := &types.ChatManage{PipelineRequest: types.PipelineRequest{Query: "Original X-21 clause?", ChatModelID: "model", EmbeddingTopK: 30, RerankTopK: 30, SearchTargets: types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb"}}}, PipelineState: types.PipelineState{Intent: types.IntentKBSearch}}
	ctx := biasContext(true)
	next := func() *PluginError { return nil }
	understand := &PluginQueryUnderstand{modelService: &stubModelService{model: model}}
	require.Nil(t, understand.OnEvent(ctx, types.QUERY_UNDERSTAND, cm, next))
	service := &biasSearchService{}
	search := &PluginSearchParallel{searchPlugin: &PluginSearch{knowledgeBaseService: service}, searchEntityPlugin: &PluginSearchEntity{}}
	require.Nil(t, search.OnEvent(ctx, types.CHUNK_SEARCH_PARALLEL, cm, next))
	require.Equal(t, 1, model.calls)
	require.Equal(t, cm.Query, service.params.QueryText)
	require.Equal(t, 30, service.params.MatchCount)
	require.False(t, service.params.DisableVectorMatch)
	require.False(t, service.params.DisableKeywordsMatch)
	require.InDelta(t, .7/1.3, service.vectorWeight, 1e-12)
	require.InDelta(t, .6/1.3, service.keywordWeight, 1e-12)
	require.Equal(t, .7, types.RRFConfigForQuery(context.Background(), &types.RetrievalConfig{RRFVectorWeight: .7, RRFKeywordWeight: .3}).RRFVectorWeight)
	require.True(t, ShouldEmitQueryUnderstandProgress(cm, ctx))
}
