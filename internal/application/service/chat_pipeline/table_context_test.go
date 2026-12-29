package chatpipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/infrastructure/chunker"
	"github.com/Tencent/WeKnora/internal/modelcontext"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestPackedTableHeaderReachesRerankChatAndGroundedEvidence(t *testing.T) {
	const header = "| Product | Price CNY | Storage GB |\n| --- | --- | --- |\n"
	var text strings.Builder
	text.WriteString(header)
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&text, "| P-%02d | %d | %d |\n", i, i+10, i+100)
	}
	result := chunker.SplitAutoWithTableParents(text.String(), chunker.SplitterConfig{Strategy: chunker.StrategyAuto, ChunkSize: 180, ChunkOverlap: 0})
	if len(result.Children) < 2 {
		t.Fatal("expected a large table")
	}
	ctx := context.Background()
	for i, c := range result.Children {
		metadata, err := json.Marshal(map[string]any{"chunking": c.AutoDecision})
		if err != nil {
			t.Fatal(err)
		}
		r := &types.SearchResult{ID: fmt.Sprint(i), KnowledgeID: "table", Content: c.Content, ContextHeader: c.ContextHeader, ChunkMetadata: metadata, ChunkType: string(types.ChunkTypeText)}
		raw := r.Content
		for stage, passage := range map[string]string{"rerank": reranking.ModelPassage(ctx, r), "chat": getEnrichedPassageForChat(ctx, r)} {
			if !strings.Contains(passage, "Price CNY") || !strings.Contains(passage, "Storage GB") {
				t.Fatalf("%s lost table labels in fragment %d: %q", stage, i, passage)
			}
		}
		rows := []*types.SearchResult{r}
		cm := &types.ChatManage{PipelineState: types.PipelineState{MergeResult: rows, RerankResult: rows}}
		registry := modelcontext.NewRegistry(true)
		registry.RegisterSearchResults(rows)
		passages := groundedPassages(cm, registry)
		if len(passages) != 1 || !strings.Contains(passages[0].Text, "Price CNY") || !strings.Contains(passages[0].Text, "Storage GB") {
			t.Fatalf("grounded evidence lost labels: %+v", passages)
		}
		if r.Content != raw {
			t.Fatal("source citation body was modified")
		}
	}
}
