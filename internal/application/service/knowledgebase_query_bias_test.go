package service

import (
	"context"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestQueryBiasReachesActualRRFFusion(t *testing.T) {
	base := &types.RetrievalConfig{RRFVectorWeight: .5, RRFKeywordWeight: .5, RRFK: 60}
	run := func(bias types.QueryRetrievalBias) []*types.IndexWithScore {
		vector := [][]*types.IndexWithScore{{{ChunkID: "vector", Score: .9}, {ChunkID: "keyword", Score: .8}}}
		keyword := [][]*types.IndexWithScore{{{ChunkID: "keyword", Score: 5}, {ChunkID: "vector", Score: 4}}}
		return fuseWithRRF(types.WithQueryRetrievalBias(context.Background(), bias), vector, keyword, base)
	}
	semantic := run(types.QueryBiasSemantic)
	keyword := run(types.QueryBiasKeyword)
	require.Len(t, semantic, 2)
	require.Len(t, keyword, 2)
	require.Equal(t, "vector", semantic[0].ChunkID)
	require.Equal(t, "keyword", keyword[0].ChunkID)
	require.Equal(t, .5, base.RRFVectorWeight)
	require.Equal(t, .5, base.RRFKeywordWeight)
}
