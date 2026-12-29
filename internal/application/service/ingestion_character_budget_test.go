package service

import (
	"github.com/Tencent/WeKnora/internal/infrastructure/chunker"
	"github.com/Tencent/WeKnora/internal/types"
	"strings"
	"testing"
	"unicode"
)

func TestIngestionConfigEnforcesCharacterCeilingWithoutLosingSource(t *testing.T) {
	cfg := buildSplitterConfigFromChunking(types.ChunkingConfig{ChunkSize: 128, ChunkOverlap: 0, Strategy: chunker.StrategyAuto})
	if !cfg.StrictChunkSize {
		t.Fatal("ingestion did not enable the configured ceiling")
	}
	for _, text := range []string{"```text\n" + strings.Repeat("source code literal\n", 90) + "```", strings.Repeat("无分隔源文本", 200), "| Name | Detail |\n| --- | --- |\n| A | " + strings.Repeat("数据", 300) + " |\n"} {
		rr := []rune(text)
		covered := make([]bool, len(rr))
		for _, c := range chunker.Split(text, cfg) {
			if len([]rune(c.EmbeddingContent())) > 128 {
				t.Fatal("ingestion ceiling bypassed")
			}
			if c.Start < 0 || c.End > len(rr) || c.End <= c.Start {
				t.Fatal("invalid source range")
			}
			body := []rune(c.Content)
			n := c.End - c.Start
			if len(body) < n || string(body[len(body)-n:]) != string(rr[c.Start:c.End]) {
				t.Fatal("source changed or synthetic prefix attributed to source")
			}
			for i := c.Start; i < c.End; i++ {
				covered[i] = true
			}
		}
		for i, r := range rr {
			if !unicode.IsSpace(r) && !covered[i] {
				t.Fatal("source text was dropped")
			}
		}
	}
}
func TestParentChildDerivationPreservesIngestionCeilingPolicy(t *testing.T) {
	cc := types.ChunkingConfig{ChunkSize: 512, ParentChunkSize: 1024, ChildChunkSize: 128, EnableParentChild: true}
	cfg := buildSplitterConfigFromChunking(cc)
	p, c := buildParentChildConfigs(cc, cfg)
	if !p.StrictChunkSize || !c.StrictChunkSize || p.ChunkSize != 1024 || c.ChunkSize != 128 {
		t.Fatal("parent/child lost the ingestion policy or their distinct budgets")
	}
}
