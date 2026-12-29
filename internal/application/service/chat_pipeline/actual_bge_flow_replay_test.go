package chatpipeline

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	repository "github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	gs "gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Workspace-only integration driver. It invokes production stages without ever
// calling a generation or judge model. A tape prevents duplicate BGE inference.
type flowModels struct {
	interfaces.ModelService
	rank rerank.Reranker
}

func (m *flowModels) GetRerankModel(context.Context, string) (rerank.Reranker, error) {
	return m.rank, nil
}

type flowTape struct {
	rerank.Reranker
	root                 string
	archived             map[string][]rerank.RankResult
	cacheHits, liveCalls int
}
type flowTapeRow struct {
	Key, Query, Origin string
	Documents          []string
	Results            []rerank.RankResult
	Seconds            float64
}

func (tape *flowTape) NamedSourceCoverage() bool { return rerank.NamedSourceCoverageFor(tape.Reranker) }

func (tape *flowTape) RerankScorePolicy() rerank.ScorePolicy {
	return rerank.ScorePolicyFor(tape.Reranker)
}

func flowKey(query string, docs []string) string {
	raw, _ := json.Marshal([]any{"912fc1215c2dbff6499700534bd8d31253af01573861abbfc43afd1fab6cce5d", 512, query, docs})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}
func (tape *flowTape) Rerank(ctx context.Context, query string, docs []string) ([]rerank.RankResult, error) {
	if len(docs) > 30 {
		return nil, fmt.Errorf("candidate budget exceeded: %d", len(docs))
	}
	key := flowKey(query, docs)
	path := filepath.Join(tape.root, key+".json")
	var saved flowTapeRow
	if raw, err := os.ReadFile(path); err == nil {
		if err = json.Unmarshal(raw, &saved); err != nil {
			return nil, err
		}
		if saved.Key != key {
			return nil, fmt.Errorf("tape mismatch")
		}
		tape.cacheHits++
		return saved.Results, nil
	}
	saved = flowTapeRow{Key: key, Query: query, Documents: docs, Origin: "exact_archived_batch"}
	results, ok := tape.archived[key]
	if !ok {
		if os.Getenv("WEKNORA_FLOW_REQUIRE_CACHE_ONLY") == "true" {
			return nil, fmt.Errorf("strict frozen-score cache miss: %s", key)
		}
		tape.liveCalls++
		saved.Origin = "live_local_cpu_once"
		start := time.Now()
		var err error
		results, err = tape.Reranker.Rerank(ctx, query, docs)
		saved.Seconds = time.Since(start).Seconds()
		if err != nil {
			return nil, err
		}
	}
	saved.Results = results
	raw, err := json.MarshalIndent(saved, "", "  ")
	if err != nil {
		return nil, err
	}
	fd, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer fd.Close()
	if _, err = fd.Write(raw); err != nil {
		return nil, err
	}
	return results, nil
}
func flowSave(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
func flowSnapshot(value any) any {
	raw, _ := json.Marshal(value)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

func TestActualBGERetrievalToContext(t *testing.T) {
	root := os.Getenv("WEKNORA_ACTUAL_FLOW_ROOT")
	if root == "" {
		t.Skip("workspace-only explicit integration run")
	}
	baselineOut := filepath.Join(root, "outputs/fts-metadata-repair")
	out := baselineOut
	if custom := os.Getenv("WEKNORA_FLOW_RESULT_DIR"); custom != "" {
		out = custom
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(root, "work/condition-repair/product"))
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	read := func(path string, value any) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(raw, value); err != nil {
			t.Fatal(err)
		}
	}
	var gate struct{ Passed bool }
	read(filepath.Join(baselineOut, "swap-kb-gate.json"), &gate)
	if !gate.Passed {
		t.Fatal("swap-KB gate not passed")
	}
	var cases []struct {
		Suite, ID, Query string
		Candidates       []*types.SearchResult
	}
	read(filepath.Join(baselineOut, "actual-app-candidates.json"), &cases)
	if len(cases) != 44 {
		t.Fatal("frozen denominator changed")
	}
	var models []types.Model
	read("config/examples/local-bge-models.json", &models)
	if policy := os.Getenv("WEKNORA_FLOW_SCORE_POLICY"); policy != "" {
		if models[1].Parameters.ExtraConfig == nil {
			models[1].Parameters.ExtraConfig = map[string]string{}
		}
		models[1].Parameters.ExtraConfig[rerank.ScorePolicyConfigKey] = policy
	}
	if policy := os.Getenv("WEKNORA_FLOW_SOURCE_COVERAGE"); policy != "" {
		if models[1].Parameters.ExtraConfig == nil {
			models[1].Parameters.ExtraConfig = map[string]string{}
		}
		models[1].Parameters.ExtraConfig[rerank.SourceCoverageConfigKey] = policy
	}
	var catalog struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if path := os.Getenv("WEKNORA_FLOW_SOURCE_CATALOG"); path != "" {
		read(path, &catalog)
		descriptors := map[string]string{}
		for _, raw := range catalog.Entries {
			var row struct {
				ID string `json:"knowledge_id"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			descriptors[row.ID] = string(raw)
		}
		for _, c := range cases {
			for _, row := range c.Candidates {
				if row.Metadata == nil {
					row.Metadata = map[string]string{}
				}
				row.Metadata["retrieval_source_descriptor"] = descriptors[row.KnowledgeID]
			}
		}
	}
	real, err := rerank.NewReranker(rerank.ConfigFromModel(&models[1], "", ""))
	if err != nil {
		t.Fatal(err)
	}
	tape := &flowTape{Reranker: real, root: filepath.Join(baselineOut, "rerank-tape"), archived: map[string][]rerank.RankResult{}}
	if err = os.MkdirAll(tape.root, 0700); err != nil {
		t.Fatal(err)
	}
	var pools []struct {
		Suite, ID, Query string
		Pool             []struct{ Passage string }
	}
	var oldScores []struct {
		Suite, ID string
		Scores    []float64
	}
	read(filepath.Join(root, "outputs/rerank-reuse/frozen-pools.json"), &pools)
	read(filepath.Join(root, "outputs/rerank-reuse/scores.json"), &oldScores)
	for _, p := range pools {
		for _, s := range oldScores {
			if s.Suite != p.Suite || s.ID != p.ID {
				continue
			}
			docs := []string{}
			rr := []rerank.RankResult{}
			for i, row := range p.Pool {
				docs = append(docs, row.Passage)
				rr = append(rr, rerank.RankResult{Index: i, RelevanceScore: s.Scores[i]})
			}
			tape.archived[flowKey(p.Query, docs)] = rr
		}
	}
	db, err := gorm.Open(gs.Open(filepath.Join(root, "work/fts-metadata-repair/app.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	chunkRepo := repository.NewChunkRepository(db)
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	promptHash := fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.Conversation.Summary.Prompt+"\x00"+cfg.Conversation.Summary.ContextTemplate)))
	modelService := &flowModels{rank: tape}
	for _, c := range cases {
		cm := &types.ChatManage{}
		cm.Query = c.Query
		cm.RewriteQuery = c.Query
		cm.Intent = types.IntentKBSearch
		cm.SearchResult = c.Candidates
		if len(cm.SearchResult) != 30 {
			t.Fatal("fixed candidate pool changed")
		}
		cm.RerankModelID = models[1].ID
		cm.RerankTopK = cfg.Conversation.RerankTopK
		cm.RerankThreshold = cfg.Conversation.RerankThreshold
		cm.VectorThreshold = cfg.Conversation.VectorThreshold
		cm.FallbackStrategy = types.FallbackStrategy(cfg.Conversation.FallbackStrategy)
		cm.SummaryConfig = types.SummaryConfig{Prompt: cfg.Conversation.Summary.Prompt, ContextTemplate: cfg.Conversation.Summary.ContextTemplate}
		cm.EvaluationSample = &types.EvaluationSample{}
		ctx := context.Background()
		next := func() *PluginError { return nil }
		if err := (&PluginRerank{modelService: modelService}).OnEvent(ctx, types.CHUNK_RERANK, cm, next); err != nil {
			if err == ErrSearchNothing {
				flowSave(t, filepath.Join(out, c.Suite+"-"+c.ID+"-flow.json"), map[string]any{"suite": c.Suite, "id": c.ID, "query": c.Query, "candidate_count": len(c.Candidates), "rerank_diagnostics": cm.RerankDiagnostics, "reranked": []any{}, "after_merge_source_refs": []any{}, "final_source_refs": []any{}, "actual_evidence": []any{}, "generation_evidence": "", "prepared_messages": []any{}, "prompt_sha256": promptHash, "stopped_at": "rerank_no_relevant_content", "generation_calls": 0, "judge_calls": 0})
				t.Logf("completed %s %s: normal no-relevant-content stop", c.Suite, c.ID)
				continue
			}
			t.Fatal(err)
		}
		if cm.RerankDiagnostics == nil || !cm.RerankDiagnostics.Applied || cm.RerankDiagnostics.Outcome == types.RerankOutcomeModelError {
			t.Fatalf("%s %s rerank failed: %+v", c.Suite, c.ID, cm.RerankDiagnostics)
		}
		reranked := flowSnapshot(cm.RerankResult)
		if err := (&PluginMerge{chunkRepo: chunkRepo}).OnEvent(ctx, types.CHUNK_MERGE, cm, next); err != nil {
			t.Fatal(err)
		}
		merged := flowSnapshot(expandCitationSources(orderedMergedReferences(cm)))
		if err := (&PluginFilterTopK{}).OnEvent(ctx, types.FILTER_TOP_K, cm, next); err != nil {
			t.Fatal(err)
		}
		if err := (&PluginIntoChatMessage{}).OnEvent(ctx, types.INTO_CHAT_MESSAGE, cm, next); err != nil {
			t.Fatal(err)
		}
		finalRefs := flowSnapshot(expandCitationSources(orderedMergedReferences(cm)))
		messages, registry := prepareMessagesWithModelContext(ctx, cm)
		messages = registry.EncodeMessages(messages)
		freezeGenerationEvidence(cm, registry, messages)
		if cm.GenerationEvidence == "" {
			t.Fatalf("%s %s empty actual evidence snapshot", c.Suite, c.ID)
		}
		result := map[string]any{"suite": c.Suite, "id": c.ID, "query": c.Query, "candidate_count": len(c.Candidates), "rerank_diagnostics": cm.RerankDiagnostics, "reranked": reranked, "after_merge_source_refs": merged, "final_source_refs": finalRefs, "actual_evidence": cm.EvaluationSample.Evidence, "generation_evidence": cm.GenerationEvidence, "prepared_messages": messages, "truncation": cm.Truncation, "prompt_sha256": promptHash, "generation_calls": 0, "judge_calls": 0, "pipeline": "actual HTTP retrieval -> PluginRerank -> PluginMerge -> PluginFilterTopK -> PluginIntoChatMessage -> encoded request evidence"}
		// Freeze citation expansion using the same live request registry, not a reconstructed index.
		citationMap := map[string]string{}
		for i := range cm.EvaluationSample.Evidence {
			handle := fmt.Sprintf("chunk://%d", i+1)
			citationMap[handle] = registry.DecodeOutputText(`<ref id="` + handle + `"/>`)
		}
		result["citation_expansion"] = citationMap
		flowSave(t, filepath.Join(out, c.Suite+"-"+c.ID+"-flow.json"), result)
		t.Logf("completed %s %s ranked=%d final_source_refs=%d", c.Suite, c.ID, len(cm.RerankResult), len(expandCitationSources(orderedMergedReferences(cm))))
	}
	flowSave(t, filepath.Join(out, "score-call-accounting.json"), map[string]any{"cache_hits": tape.cacheHits, "new_inference_calls": tape.liveCalls, "strict_cache_only": os.Getenv("WEKNORA_FLOW_REQUIRE_CACHE_ONLY") == "true"})
}

func TestIndependentRAGToContext(t *testing.T) {
	root := os.Getenv("WEKNORA_NEW_FLOW_ROOT")
	if root == "" {
		t.Skip("workspace-only explicit integration run")
	}
	baselineOut := filepath.Join(root, "outputs/fts-metadata-repair")
	out := baselineOut
	if custom := os.Getenv("WEKNORA_FLOW_RESULT_DIR"); custom != "" {
		out = custom
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(root, "work/condition-repair/product"))
	t.Setenv("SSRF_WHITELIST", "127.0.0.1")
	read := func(path string, value any) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(raw, value); err != nil {
			t.Fatal(err)
		}
	}
	var gate struct{ Passed bool }
	read(filepath.Join(baselineOut, "swap-kb-gate.json"), &gate)
	if !gate.Passed {
		t.Fatal("swap-KB gate not passed")
	}
	var cases []struct {
		Suite, ID, Query string
		Candidates       []*types.SearchResult
	}
	read(filepath.Join(root, "outputs/final-three/new-candidates.json"), &cases)
	if len(cases) != 6 {
		t.Fatal("frozen denominator changed")
	}
	var models []types.Model
	read("config/examples/local-bge-models.json", &models)
	if policy := os.Getenv("WEKNORA_FLOW_SCORE_POLICY"); policy != "" {
		if models[1].Parameters.ExtraConfig == nil {
			models[1].Parameters.ExtraConfig = map[string]string{}
		}
		models[1].Parameters.ExtraConfig[rerank.ScorePolicyConfigKey] = policy
	}
	if policy := os.Getenv("WEKNORA_FLOW_SOURCE_COVERAGE"); policy != "" {
		if models[1].Parameters.ExtraConfig == nil {
			models[1].Parameters.ExtraConfig = map[string]string{}
		}
		models[1].Parameters.ExtraConfig[rerank.SourceCoverageConfigKey] = policy
	}
	var catalog struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if path := os.Getenv("WEKNORA_FLOW_SOURCE_CATALOG"); path != "" {
		read(path, &catalog)
		descriptors := map[string]string{}
		for _, raw := range catalog.Entries {
			var row struct {
				ID string `json:"knowledge_id"`
			}
			if err := json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			descriptors[row.ID] = string(raw)
		}
		for _, c := range cases {
			for _, row := range c.Candidates {
				if row.Metadata == nil {
					row.Metadata = map[string]string{}
				}
				row.Metadata["retrieval_source_descriptor"] = descriptors[row.KnowledgeID]
			}
		}
	}
	real, err := rerank.NewReranker(rerank.ConfigFromModel(&models[1], "", ""))
	if err != nil {
		t.Fatal(err)
	}
	tape := &flowTape{Reranker: real, root: filepath.Join(root, "outputs/final-three/new-rerank-tape"), archived: map[string][]rerank.RankResult{}}
	if err = os.MkdirAll(tape.root, 0700); err != nil {
		t.Fatal(err)
	}
	var pools []struct {
		Suite, ID, Query string
		Pool             []struct{ Passage string }
	}
	var oldScores []struct {
		Suite, ID string
		Scores    []float64
	}
	read(filepath.Join(root, "outputs/rerank-reuse/frozen-pools.json"), &pools)
	read(filepath.Join(root, "outputs/rerank-reuse/scores.json"), &oldScores)
	for _, p := range pools {
		for _, s := range oldScores {
			if s.Suite != p.Suite || s.ID != p.ID {
				continue
			}
			docs := []string{}
			rr := []rerank.RankResult{}
			for i, row := range p.Pool {
				docs = append(docs, row.Passage)
				rr = append(rr, rerank.RankResult{Index: i, RelevanceScore: s.Scores[i]})
			}
			tape.archived[flowKey(p.Query, docs)] = rr
		}
	}
	db, err := gorm.Open(gs.Open(filepath.Join(root, "outputs/final-three/new-merge.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	chunkRepo := repository.NewChunkRepository(db)
	cfg, err := config.LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	promptHash := fmt.Sprintf("%x", sha256.Sum256([]byte(cfg.Conversation.Summary.Prompt+"\x00"+cfg.Conversation.Summary.ContextTemplate)))
	modelService := &flowModels{rank: tape}
	for _, c := range cases {
		cm := &types.ChatManage{}
		cm.Query = c.Query
		cm.RewriteQuery = c.Query
		cm.Intent = types.IntentKBSearch
		cm.SearchResult = c.Candidates
		if len(cm.SearchResult) != 30 {
			t.Fatal("fixed candidate pool changed")
		}
		cm.RerankModelID = models[1].ID
		cm.RerankTopK = cfg.Conversation.RerankTopK
		cm.RerankThreshold = cfg.Conversation.RerankThreshold
		cm.VectorThreshold = cfg.Conversation.VectorThreshold
		cm.FallbackStrategy = types.FallbackStrategy(cfg.Conversation.FallbackStrategy)
		cm.SummaryConfig = types.SummaryConfig{Prompt: cfg.Conversation.Summary.Prompt, ContextTemplate: cfg.Conversation.Summary.ContextTemplate}
		cm.EvaluationSample = &types.EvaluationSample{}
		ctx := context.Background()
		next := func() *PluginError { return nil }
		if err := (&PluginRerank{modelService: modelService}).OnEvent(ctx, types.CHUNK_RERANK, cm, next); err != nil {
			if err == ErrSearchNothing {
				flowSave(t, filepath.Join(out, c.Suite+"-"+c.ID+"-flow.json"), map[string]any{"suite": c.Suite, "id": c.ID, "query": c.Query, "candidate_count": len(c.Candidates), "rerank_diagnostics": cm.RerankDiagnostics, "reranked": []any{}, "after_merge_source_refs": []any{}, "final_source_refs": []any{}, "actual_evidence": []any{}, "generation_evidence": "", "prepared_messages": []any{}, "prompt_sha256": promptHash, "stopped_at": "rerank_no_relevant_content", "generation_calls": 0, "judge_calls": 0})
				t.Logf("completed %s %s: normal no-relevant-content stop", c.Suite, c.ID)
				continue
			}
			t.Fatal(err)
		}
		if cm.RerankDiagnostics == nil || !cm.RerankDiagnostics.Applied || cm.RerankDiagnostics.Outcome == types.RerankOutcomeModelError {
			t.Fatalf("%s %s rerank failed: %+v", c.Suite, c.ID, cm.RerankDiagnostics)
		}
		reranked := flowSnapshot(cm.RerankResult)
		if err := (&PluginMerge{chunkRepo: chunkRepo}).OnEvent(ctx, types.CHUNK_MERGE, cm, next); err != nil {
			t.Fatal(err)
		}
		merged := flowSnapshot(expandCitationSources(orderedMergedReferences(cm)))
		if err := (&PluginFilterTopK{}).OnEvent(ctx, types.FILTER_TOP_K, cm, next); err != nil {
			t.Fatal(err)
		}
		if err := (&PluginIntoChatMessage{}).OnEvent(ctx, types.INTO_CHAT_MESSAGE, cm, next); err != nil {
			t.Fatal(err)
		}
		finalRefs := flowSnapshot(expandCitationSources(orderedMergedReferences(cm)))
		messages, registry := prepareMessagesWithModelContext(ctx, cm)
		messages = registry.EncodeMessages(messages)
		freezeGenerationEvidence(cm, registry, messages)
		if cm.GenerationEvidence == "" {
			t.Fatalf("%s %s empty actual evidence snapshot", c.Suite, c.ID)
		}
		result := map[string]any{"suite": c.Suite, "id": c.ID, "query": c.Query, "candidate_count": len(c.Candidates), "rerank_diagnostics": cm.RerankDiagnostics, "reranked": reranked, "after_merge_source_refs": merged, "final_source_refs": finalRefs, "actual_evidence": cm.EvaluationSample.Evidence, "generation_evidence": cm.GenerationEvidence, "prepared_messages": messages, "truncation": cm.Truncation, "prompt_sha256": promptHash, "generation_calls": 0, "judge_calls": 0, "pipeline": "actual HTTP retrieval -> PluginRerank -> PluginMerge -> PluginFilterTopK -> PluginIntoChatMessage -> encoded request evidence"}
		// Freeze citation expansion using the same live request registry, not a reconstructed index.
		citationMap := map[string]string{}
		for i := range cm.EvaluationSample.Evidence {
			handle := fmt.Sprintf("chunk://%d", i+1)
			citationMap[handle] = registry.DecodeOutputText(`<ref id="` + handle + `"/>`)
		}
		result["citation_expansion"] = citationMap
		flowSave(t, filepath.Join(out, c.Suite+"-"+c.ID+"-flow.json"), result)
		t.Logf("completed %s %s ranked=%d final_source_refs=%d", c.Suite, c.ID, len(cm.RerankResult), len(expandCitationSources(orderedMergedReferences(cm))))
	}
	flowSave(t, filepath.Join(out, "score-call-accounting.json"), map[string]any{"cache_hits": tape.cacheHits, "new_inference_calls": tape.liveCalls, "strict_cache_only": os.Getenv("WEKNORA_FLOW_REQUIRE_CACHE_ONLY") == "true"})
}
