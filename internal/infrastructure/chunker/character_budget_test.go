package chunker

import (
	"strings"
	"testing"
)

func TestCharacterBudgetCannotBeBypassedByProtectedSource(t *testing.T) {
	docs := []string{
		"```text\n" + strings.Repeat("unmodified literal code content\n", 70) + "```",
		"$$" + strings.Repeat("x + y ", 300) + "$$",
		"| Name | Detail |\n| --- | --- |\n| Entry | " + strings.Repeat("长内容", 300) + " |\n",
		strings.Repeat("无空白字符", 500),
	}
	for _, strategy := range []string{StrategyLegacy, StrategyAuto, StrategyHeading, StrategyHeuristic} {
		for _, doc := range docs {
			cfg := SplitterConfig{ChunkSize: 128, StrictChunkSize: true, ChunkOverlap: 0, Strategy: strategy}
			for _, chunks := range [][]Chunk{Split(doc, cfg), SplitText(doc, cfg)} {
				assertChunkEmbeddingBudget(t, chunks, 128)
				assertChunkSourceSpans(t, chunks, doc)
				if got := restoreTextFromChunks(chunks); got != doc {
					t.Fatalf("%s source changed", strategy)
				}
			}
		}
	}
}
func TestBudgetSplitPreservesDecisionMetadata(t *testing.T) {
	decision := &AutoDecision{}
	text := strings.Repeat("source ", 80)
	out := enforceChunkBudget([]Chunk{{Content: text, Start: 0, End: runeLen(text), AutoDecision: decision}}, 128)
	for _, c := range out {
		if c.AutoDecision != decision {
			t.Fatal("source decision metadata was dropped")
		}
	}
}
