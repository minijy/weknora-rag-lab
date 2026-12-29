package chunker

import (
	"github.com/stretchr/testify/require"
	"testing"
)

func TestRetiredPropositionUsesStructuralAuto(t *testing.T) {
	text := "# Service policy\n\n## Requirements\n\nRequests must carry a valid identifier.\n\n## Exceptions\n\nOffline clients may retry later.\n"
	cfg := SplitterConfig{Strategy: "proposition", ChunkSize: 128, ChunkOverlap: 0, StrictChunkSize: true}
	normalized := NormalizeSplitterConfig(cfg)
	require.Equal(t, StrategyAuto, normalized.Strategy)
	require.Zero(t, normalized.TokenLimit, "retired model path must not impose its old hidden token limit")
	require.Equal(t, Split(text, normalized), Split(text, cfg))
	got, diagnostics := SplitWithDiagnostics(text, cfg)
	require.Equal(t, TierAuto, diagnostics.SelectedTier)
	require.Equal(t, Split(text, normalized), got)
	parent, child := DeriveParentChildConfigs(normalized, 256, 128)
	require.Equal(t, StrategyAuto, parent.Strategy)
	require.Equal(t, StrategyAuto, child.Strategy)
}
