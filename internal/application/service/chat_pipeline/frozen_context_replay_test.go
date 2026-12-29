package chatpipeline

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/token"
	repository "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	gs "gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Explicitly opted-in offline integration: frozen ranked hits enter the real
// merge, filter, budget, message encoding and citation registry. No model calls.
func TestFrozenContextReplay(t *testing.T) {
	input := os.Getenv("WEKNORA_CONTEXT_REPLAY_INPUT")
	if input == "" {
		t.Skip("explicit offline replay only")
	}
	var corpus struct {
		Cases []struct {
			ID             string                `json:"id"`
			Query          string                `json:"query"`
			Ranked         []*types.SearchResult `json:"ranked"`
			FrozenMessages []chat.Message        `json:"frozen_messages"`
		} `json:"cases"`
	}
	raw, err := os.ReadFile(input)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &corpus))
	db, err := gorm.Open(gs.Open("file:"+os.Getenv("WEKNORA_CONTEXT_REPLAY_DB")+"?mode=ro"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	defer sqlDB.Close()
	repo := repository.NewChunkRepository(db)
	out := os.Getenv("WEKNORA_CONTEXT_REPLAY_OUTPUT")
	require.NoError(t, os.MkdirAll(out, 0700))
	estimator, err := token.NewEstimator()
	require.NoError(t, err)
	for _, c := range corpus.Cases {
		require.LessOrEqual(t, len(c.Ranked), 30)
		cm := &types.ChatManage{}
		cm.Query, cm.RewriteQuery, cm.Intent = c.Query, c.Query, types.IntentKBSearch
		cm.RerankTopK, cm.RerankResult = 30, c.Ranked
		cm.SummaryConfig = types.SummaryConfig{Prompt: "Frozen replay: source assembly only.", ContextTemplate: "{{contexts}}\n\n{{query}}"}
		cm.EvaluationSample = &types.EvaluationSample{}
		next := func() *PluginError { return nil }
		require.Nil(t, (&PluginMerge{chunkRepo: repo}).OnEvent(t.Context(), types.CHUNK_MERGE, cm, next), c.ID)
		if os.Getenv("WEKNORA_CONTEXT_INVENTORY_ONLY") == "true" {
			var sources []types.EvaluationEvidence
			tokens := 0
			for _, source := range expandCitationSources(orderedMergedReferences(cm)) {
				text := getEnrichedPassageForChat(t.Context(), source)
				tokens += estimator.EstimateString(text)
				sources = append(sources, types.EvaluationEvidence{ChunkID: source.ID, KnowledgeID: source.KnowledgeID, PassageID: source.ChunkIndex, Text: text})
			}
			raw, err := json.MarshalIndent(map[string]any{"id": c.ID, "candidate_count": len(c.Ranked), "sources": sources, "source_tokens": tokens, "model_calls": 0}, "", "  ")
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(out, c.ID+".json"), raw, 0600))
			continue
		}
		beforeRaw, err := json.Marshal(cm.MergeResult)
		require.NoError(t, err)
		require.Nil(t, (&PluginFilterTopK{}).OnEvent(t.Context(), types.FILTER_TOP_K, cm, next), c.ID)
		require.Nil(t, (&PluginIntoChatMessage{}).OnEvent(t.Context(), types.INTO_CHAT_MESSAGE, cm, next), c.ID)
		messages, registry := prepareMessagesWithModelContext(t.Context(), cm)
		messages = registry.EncodeMessages(messages)
		freezeGenerationEvidence(cm, registry, messages)
		projectedMessages := append([]chat.Message(nil), c.FrozenMessages...)
		projectionCount, oldInputTokens, projectedInputTokens := 0, 0, 0
		retrievalEnvelope := regexp.MustCompile(`(?s)<retrieval type="knowledge".*?</retrieval>`)
		for i, message := range projectedMessages {
			oldInputTokens += estimator.EstimateString(message.Content)
			if message.Role == "user" {
				matches := retrievalEnvelope.FindAllStringIndex(message.Content, -1)
				if len(matches) == 1 {
					m := matches[0]
					projectedMessages[i].Content = message.Content[:m[0]] + cm.GenerationEvidence + message.Content[m[1]:]
					projectionCount++
				}
			}
			projectedInputTokens += estimator.EstimateString(projectedMessages[i].Content)
		}
		if len(c.FrozenMessages) > 0 {
			require.Equal(t, 1, projectionCount, c.ID)
		}
		total := 0
		for _, e := range cm.EvaluationSample.Evidence {
			total += estimator.EstimateString(e.Text)
		}
		maxTokens, maxPassages := ordinaryRAGContextLimits()
		require.LessOrEqual(t, total, maxTokens, c.ID)
		require.LessOrEqual(t, len(cm.EvaluationSample.Evidence), maxPassages, c.ID)
		require.NotEmpty(t, cm.GenerationEvidence, c.ID)
		result := map[string]any{"id": c.ID, "candidate_count": len(c.Ranked), "before_budget": json.RawMessage(beforeRaw), "sources": cm.EvaluationSample.Evidence, "source_tokens": total, "generation_evidence": cm.GenerationEvidence, "messages": messages, "projected_actual_messages": projectedMessages, "old_input_text_tokens": oldInputTokens, "projected_input_text_tokens": projectedInputTokens, "projection_not_a_model_request": true, "truncation": cm.Truncation, "generation_calls": 0, "judge_calls": 0}
		raw, err := json.MarshalIndent(result, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(out, c.ID+".json"), raw, 0600))
	}
	t.Logf("Offline replay complete: %d cases", len(corpus.Cases))
}
