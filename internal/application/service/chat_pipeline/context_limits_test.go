package chatpipeline

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOrdinaryRAGContextCapacityIsExplicitAndBackwardCompatible(t *testing.T) {
	for _, tc := range []struct {
		tokens, passages         string
		wantTokens, wantPassages int
	}{
		{"", "", 4000, 20}, {"bad", "-1", 4000, 20}, {"0", "0", 4000, 20}, {"32768", "128", 32768, 128},
	} {
		t.Run(tc.tokens+"/"+tc.passages, func(t *testing.T) {
			t.Setenv("RAG_CONTEXT_MAX_TOKENS", tc.tokens)
			t.Setenv("RAG_CONTEXT_MAX_PASSAGES", tc.passages)
			a, b := ordinaryRAGContextLimits()
			require.Equal(t, tc.wantTokens, a)
			require.Equal(t, tc.wantPassages, b)
		})
	}
}
