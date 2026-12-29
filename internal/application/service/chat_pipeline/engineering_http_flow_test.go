package chatpipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	repository "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	gs "gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Explicit engineering verification of the ordinary chat stages. HTTP recall
// freezes 30 rows; the real local reranker and citation assembler run once.
// Neither generation nor judge models are constructed.
func TestEngineeringHTTPToContext(t *testing.T) {
	root := os.Getenv("WEKNORA_ENGINEERING_FLOW_ROOT")
	if root == "" {
		t.Skip("explicit local engineering verification")
	}
	t.Chdir(filepath.Join(root, "work/condition-repair/product"))
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	out := filepath.Join(root, "outputs/engineering-completion")
	runtime := filepath.Join(root, "work/engineering-completion/runtime")
	db, err := gorm.Open(gs.Open("file:"+filepath.Join(runtime, "app.db")+"?mode=ro"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	defer sqlDB.Close()
	var model types.Model
	require.NoError(t, db.Where("type = ?", "Rerank").First(&model).Error)
	real, err := rerank.NewReranker(rerank.ConfigFromModel(&model, "", ""))
	require.NoError(t, err)
	tape := &flowTape{Reranker: real, root: filepath.Join(out, "rerank-tape"), archived: map[string][]rerank.RankResult{}}
	require.NoError(t, os.MkdirAll(tape.root, 0700))
	require.NoError(t, os.MkdirAll(filepath.Join(out, "flow"), 0700))
	cfg, err := config.LoadConfig()
	require.NoError(t, err)
	paths, err := filepath.Glob(filepath.Join(out, "retrieval", "*.json"))
	require.NoError(t, err)
	for _, p := range paths {
		if strings.HasSuffix(p, ".failed.json") {
			continue
		}
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		var row struct {
			ID, Question string
			Response     struct {
				Data []*types.SearchResult `json:"data"`
			}
			Delta map[string]int `json:"local_model_delta"`
		}
		require.NoError(t, json.Unmarshal(raw, &row))
		if row.Delta["errors"] != 0 || row.Delta["embedding_requests"] != 1 || row.Delta["rerank_requests"] != 0 {
			continue
		}
		target := filepath.Join(out, "flow", row.ID+".json")
		if _, err := os.Stat(target); err == nil {
			continue
		}
		require.NotEmpty(t, row.Response.Data)
		require.LessOrEqual(t, len(row.Response.Data), 30)
		// HTTP intentionally omits internal revision/header fields. Restore
		// them from the same frozen storage snapshot before chat replay.
		for _, hit := range row.Response.Data {
			var stored types.Chunk
			require.NoError(t, db.Where("id = ?", hit.ID).First(&stored).Error)
			require.Equal(t, stored.Content, hit.Content, row.ID)
			hit.ContentRevision = stored.ContentRevision
			hit.ContextHeader = stored.ContextHeader
			hit.ChunkMetadata = stored.Metadata
		}
		cm := &types.ChatManage{}
		cm.Query = row.Question
		cm.RewriteQuery = row.Question
		cm.Intent = types.IntentKBSearch
		cm.SearchResult = row.Response.Data
		cm.RerankModelID = model.ID
		cm.RerankTopK = 30
		cm.RerankThreshold = 0.3
		cm.VectorThreshold = 0.2
		cm.FallbackStrategy = types.FallbackStrategyFixed
		cm.SummaryConfig = types.SummaryConfig{Prompt: cfg.Conversation.Summary.Prompt, ContextTemplate: cfg.Conversation.Summary.ContextTemplate}
		cm.EvaluationSample = &types.EvaluationSample{}
		next := func() *PluginError { return nil }
		require.Nil(t, (&PluginRerank{modelService: &flowModels{rank: tape}}).OnEvent(t.Context(), types.CHUNK_RERANK, cm, next), row.ID)
		require.True(t, cm.RerankDiagnostics.Applied, row.ID)
		require.LessOrEqual(t, len(cm.EvaluationSample.RerankInputs), 30)
		ranked := flowSnapshot(cm.RerankResult)
		require.Nil(t, (&PluginMerge{chunkRepo: repository.NewChunkRepository(db)}).OnEvent(t.Context(), types.CHUNK_MERGE, cm, next), row.ID)
		merged := flowSnapshot(expandCitationSources(orderedMergedReferences(cm)))
		require.Nil(t, (&PluginFilterTopK{}).OnEvent(t.Context(), types.FILTER_TOP_K, cm, next), row.ID)
		require.Nil(t, (&PluginIntoChatMessage{}).OnEvent(t.Context(), types.INTO_CHAT_MESSAGE, cm, next), row.ID)
		messages, registry := prepareMessagesWithModelContext(t.Context(), cm)
		messages = registry.EncodeMessages(messages)
		freezeGenerationEvidence(cm, registry, messages)
		require.NotEmpty(t, cm.GenerationEvidence, row.ID)
		flowSave(t, target, map[string]any{"id": row.ID, "query": row.Question, "candidate_count": len(row.Response.Data), "reranked": ranked, "rerank_diagnostics": cm.RerankDiagnostics, "actual_rerank_inputs": cm.EvaluationSample.RerankInputs, "before_budget": merged, "sources": cm.EvaluationSample.Evidence, "generation_evidence": cm.GenerationEvidence, "messages": messages, "generation_calls": 0, "judge_calls": 0})
		t.Logf("%s actual ordinary RAG stages complete, %d sources", row.ID, len(cm.EvaluationSample.Evidence))
	}
	flowSave(t, filepath.Join(out, "rerank-accounting.json"), map[string]any{"new_local_rerank_calls": tape.liveCalls, "exact_cache_hits": tape.cacheHits, "generation_calls": 0, "judge_calls": 0})
}
