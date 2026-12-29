package types

import (
	"context"
	"encoding/json"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestQueryBiasWeightsAreRequestLocalAndKeepBothChannels(t *testing.T) {
	base := &RetrievalConfig{RRFK: 60, RRFVectorWeight: .7, RRFKeywordWeight: .3, EmbeddingTopK: 30, RerankTopK: 30}
	for _, bias := range []QueryRetrievalBias{QueryBiasBalanced, QueryBiasSemantic, QueryBiasKeyword, QueryRetrievalBias("untrusted")} {
		cfg := RRFConfigForQuery(WithQueryRetrievalBias(context.Background(), bias), base)
		v, k := cfg.GetEffectiveRRFWeights()
		require.Positive(t, v)
		require.Positive(t, k)
		require.Equal(t, 30, cfg.EmbeddingTopK)
		require.Equal(t, 30, cfg.RerankTopK)
		require.Equal(t, 60, cfg.RRFK)
		if bias == QueryBiasSemantic {
			require.InDelta(t, 2*(.7/.3), v/k, 1e-12)
		}
		if bias == QueryBiasKeyword {
			require.InDelta(t, (.7/.3)/2, v/k, 1e-12)
		}
		require.Equal(t, .7, base.RRFVectorWeight)
		require.Equal(t, .3, base.RRFKeywordWeight)
	}
	require.Same(t, base, RRFConfigForQuery(context.Background(), base))
	require.Same(t, base, RRFConfigForQuery(WithQueryRetrievalBias(context.Background(), QueryBiasBalanced), base))
}
func TestQueryBiasConfigRoundTripAndDefaultOff(t *testing.T) {
	var cfg RetrievalConfig
	require.NoError(t, json.Unmarshal([]byte(`{"embedding_top_k":30}`), &cfg))
	require.False(t, cfg.QueryBiasEnabled)
	cfg.QueryBiasEnabled = true
	value, err := cfg.Value()
	require.NoError(t, err)
	var got RetrievalConfig
	require.NoError(t, got.Scan(value))
	require.True(t, got.QueryBiasEnabled)
	cm := &ChatManage{PipelineState: PipelineState{QueryBias: &QueryBiasDiagnostics{Status: "applied", Bias: QueryBiasKeyword}}}
	cloned := cm.Clone()
	require.Equal(t, cm.QueryBias, cloned.QueryBias)
	require.NotSame(t, cm.QueryBias, cloned.QueryBias)
}
