package types

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestKnowledgeParseArtifactStatePreservesExistingMetadata(t *testing.T) {
	knowledge := &Knowledge{Metadata: JSON(`{"process_overrides":{"parser_engine":"builtin"}}`)}
	state := &KnowledgeParseArtifactState{
		SchemaVersion: "1.0", Attempt: 3, UpdatedAt: time.Now(),
		Report:    ParseQualityReport{Status: "partial", UnresolvedBlocks: 1},
		Artifacts: []ParseArtifactRef{{Kind: "parse_manifest", Path: "local://manifest.json"}},
	}
	require.NoError(t, knowledge.SetParseArtifactState(state))
	got, err := knowledge.ParseArtifactState()
	require.NoError(t, err)
	require.Equal(t, 3, got.Attempt)
	metadata, err := knowledge.Metadata.Map()
	require.NoError(t, err)
	require.Contains(t, metadata, "process_overrides")
}
