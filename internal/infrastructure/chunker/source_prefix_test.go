package chunker

import (
	"github.com/stretchr/testify/require"
	"strings"
	"testing"
)

func TestStrictCarriedTableHeadersAreContextNotSource(t *testing.T) {
	for _, header := range []string{"| Name | Required action |\n| --- | --- |\n", "| 名称 | 条件 |\n| --- | --- |\n"} {
		text := header
		for i := 0; i < 24; i++ {
			text += "| record | " + strings.Repeat("未经改写的正文 ", 5) + "|\n"
		}
		for _, strategy := range []string{StrategyLegacy, StrategyAuto} {
			cfg := SplitterConfig{ChunkSize: 256, StrictChunkSize: true, Strategy: strategy}
			for _, chunks := range [][]Chunk{Split(text, cfg), SplitText(text, cfg)} {
				assertChunkSourceSpans(t, chunks, text)
				assertChunkEmbeddingBudget(t, chunks, 256)
				require.Equal(t, text, restoreTextFromChunks(chunks))
				contextual := 0
				for _, c := range chunks {
					if c.ContextHeader != "" {
						contextual++
						require.Contains(t, c.ContextHeader, strings.Split(header, "\n")[0])
					}
				}
				require.Positive(t, contextual, "table continuation must retain its header for embedding")
			}
		}
	}
}

func TestVerifiedPrefixSeparationDoesNotGuessOffsetsOrLoseMetadata(t *testing.T) {
	decision := &AutoDecision{}
	source := "original source body"
	chunks := []Chunk{{Content: "| Label |\n" + source, Start: 0, End: runeLen(source), AutoDecision: decision, ContextHeader: "# Context"}}
	got := separateVerifiedSourcePrefixes(source, chunks)
	require.Equal(t, source, got[0].Content)
	require.Equal(t, "# Context\n\n| Label |", got[0].ContextHeader)
	require.Same(t, decision, got[0].AutoDecision)
	unclear := []Chunk{{Content: "synthetic different body", Start: 0, End: runeLen(source)}}
	require.Equal(t, unclear, separateVerifiedSourcePrefixes(source, append([]Chunk(nil), unclear...)))
}
