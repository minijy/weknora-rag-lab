package chatpipeline

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/tracing/langfuse"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// PluginRerank implements reranking functionality for chat pipeline
type PluginRerank struct {
	modelService interfaces.ModelService // Service to access rerank models
	// kbService reads the images of image hits for a reranker that scores
	// images. Nil scores them by their text.
	kbService interfaces.KnowledgeBaseService
}

// NewPluginRerank creates a new rerank plugin instance
func NewPluginRerank(
	eventManager *EventManager, modelService interfaces.ModelService, kbService interfaces.KnowledgeBaseService,
) *PluginRerank {
	res := &PluginRerank{
		modelService: modelService,
		kbService:    kbService,
	}
	eventManager.Register(res)
	return res
}

// ActivationEvents returns the event types this plugin handles
func (p *PluginRerank) ActivationEvents() []types.EventType {
	return []types.EventType{types.CHUNK_RERANK}
}

// Scoped legal or case records require citation validation. An unavailable
// ranking service must not silently switch those requests to ordinary streaming.
func requiresGroundedRerank(cm *types.ChatManage) bool {
	return requestsGroundedExtract(cm) && slices.ContainsFunc(cm.SearchResult, func(row *types.SearchResult) bool {
		return row != nil && groundingSourceScope(row.Metadata) != ""
	})
}

// OnEvent handles reranking events in the chat pipeline
func (p *PluginRerank) OnEvent(ctx context.Context,
	eventType types.EventType, chatManage *types.ChatManage, next func() *PluginError,
) *PluginError {
	chatManage.SourceCoverageAnchorIDs = nil
	if !chatManage.NeedsRetrieval() {
		return next()
	}
	pipelineInfo(ctx, "Rerank", "input", map[string]interface{}{
		"session_id":    chatManage.SessionID,
		"candidate_cnt": len(chatManage.SearchResult),
		"rerank_model":  chatManage.RerankModelID,
		"rerank_thresh": chatManage.RerankThreshold,
		"rewrite_query": chatManage.RewriteQuery,
	})
	diag := &types.RerankDiagnostics{
		ModelID:            chatManage.RerankModelID,
		Threshold:          chatManage.RerankThreshold,
		EffectiveThreshold: chatManage.RerankThreshold,
		CandidateCount:     len(chatManage.SearchResult),
		ResultCount:        len(chatManage.SearchResult),
	}
	chatManage.RerankDiagnostics = diag
	if len(chatManage.SearchResult) == 0 {
		diag.Outcome = types.RerankOutcomeNoCandidates
		pipelineInfo(ctx, "Rerank", "skip", map[string]interface{}{
			"reason": "empty_search_result",
		})
		return next()
	}
	// A pure-image query carries no text to rerank with. Calling the model
	// with an empty query only earns a vendor rejection — recorded as
	// model_error with the vendor's complaint in the diagnostics — before the
	// retrieval order is returned anyway. The candidates and their image
	// content stand on their own.
	if strings.TrimSpace(chatManage.RewriteQuery) == "" {
		diag.Outcome = types.RerankOutcomeNoQuery
		pipelineWarn(ctx, "Rerank", "skip", map[string]interface{}{
			"reason": "empty_query",
		})
		return next()
	}
	strictGrounding := requiresGroundedRerank(chatManage)
	if chatManage.RerankModelID == "" {
		diag.Outcome = types.RerankOutcomeNoModel
		pipelineWarn(ctx, "Rerank", "skip", map[string]interface{}{
			"reason": "empty_model_id",
		})
		if strictGrounding {
			return stopGroundedRerank(ctx, diag)
		}
		return next()
	}

	// Get rerank model from service. A model that cannot be loaded (deleted,
	// misconfigured) degrades to retrieval order like a failed rerank call,
	// as the search APIs do, rather than failing every turn of the session.
	rerankModel, err := p.modelService.GetRerankModel(ctx, chatManage.RerankModelID)
	if err != nil {
		diag.Outcome = types.RerankOutcomeModelUnavailable
		diag.Error = err.Error()
		if strictGrounding {
			return stopGroundedRerank(ctx, diag)
		}
		pipelineWarn(ctx, "Rerank", "get_model_fallback", map[string]interface{}{
			"model_id": chatManage.RerankModelID,
			"error":    err.Error(),
		})
		return next()
	}

	rerankCtx, rerankSpan := langfuse.GetManager().StartSpan(ctx, langfuse.SpanOptions{
		Name: "rerank",
		Input: map[string]interface{}{
			"query":           chatManage.RewriteQuery,
			"candidate_count": len(chatManage.SearchResult),
			"rerank_model_id": chatManage.RerankModelID,
			"threshold":       chatManage.RerankThreshold,
			"rerank_top_k":    chatManage.RerankTopK,
			"faq_priority":    chatManage.FAQPriorityEnabled,
			"faq_score_boost": chatManage.FAQScoreBoost,
		},
		Metadata: map[string]interface{}{
			"session_id": chatManage.SessionID,
		},
	})
	ctx = rerankCtx

	logRerankInputScoreSample(ctx, chatManage.SearchResult)
	p.skipDisabledGeneratedQuestions(ctx, chatManage.SearchResult)

	opts := reranking.Options{
		Threshold:        chatManage.RerankThreshold,
		TopK:             max(1, chatManage.RerankTopK),
		MaxCandidates:    max(reranking.DefaultMaxCandidates, chatManage.RerankTopK),
		FallbackMinScore: reranking.FallbackMinScore(chatManage.SearchTargets.HasRecallThresholdOverride()),
		ImageKeepScore:   reranking.ImageKeepScoreFor(chatManage.VectorThreshold),
	}
	// A fixed no-evidence response means an all-rejected rerank should go
	// through the fallback path, even when the caller scoped it to documents.
	if chatManage.FallbackStrategy == types.FallbackStrategyFixed {
		opts.FallbackMinScore = math.Inf(1)
		opts.RestoreOverlappingLead = chatManage.CitationsEnabled() && !chatManage.WebSearchEnabled
		opts.CompletePDFSentence = strictGrounding
	}
	if p.kbService != nil {
		opts.LoadImage = p.kbService.ReadChunkImage
	}
	if chatManage.FAQPriorityEnabled {
		opts.FAQScoreBoost = chatManage.FAQScoreBoost
	}
	res := reranking.Rerank(ctx, rerankModel, chatManage.RewriteQuery, chatManage.SearchResult, opts)
	if sample := chatManage.EvaluationSample; sample != nil {
		sample.RerankQuery = chatManage.RewriteQuery
		sample.RerankInputs = make([]types.EvaluationEvidence, len(res.Candidates))
		for i, row := range res.Candidates {
			sample.RerankInputs[i] = types.EvaluationEvidence{
				ChunkID: row.ID, KnowledgeID: row.KnowledgeID, PassageID: row.ChunkIndex,
				Text: res.Passages[i], SourceLocators: row.SourceLocators,
			}
		}
	}
	*diag = res.Diagnostics
	diag.ModelID = chatManage.RerankModelID

	if diag.Outcome == types.RerankOutcomeModelError {
		if strictGrounding {
			rerankSpan.Finish(map[string]interface{}{
				"stage": "grounded_rerank_failed", "error": diag.Error,
			}, nil, nil)
			return stopGroundedRerank(ctx, diag)
		}
		// Rerank API failed — fall back to the retrieval results so the
		// pipeline can still return something useful to the caller.
		pipelineWarn(ctx, "Rerank", "api_error_fallback", map[string]interface{}{
			"error":         diag.Error,
			"candidate_cnt": diag.CandidateCount,
		})
		chatManage.SearchResult = res.Results
		rerankSpan.Finish(map[string]interface{}{
			"stage":           "api_error_fallback",
			"candidate_count": diag.CandidateCount,
			"error":           diag.Error,
		}, nil, nil)
		return next()
	}

	var publicPool []*types.SearchResult
	if supportsGroundedExtract(chatManage) {
		publicPool = publicGroundedEvidencePool(res)
		candidate, score, consensus := inspectGroundedConsensus(res)
		if consensus != nil {
			pipelineInfo(ctx, "Rerank", "grounded_consensus_check", consensus)
		}
		outcome := types.RerankOutcomeGroundedConsensus
		if candidate == nil && len(res.Results) == 0 && len(publicPool) > 1 &&
			res.Diagnostics.TopScore >= reranking.DefaultFallbackMinScore {
			candidate, score = publicPool[0], publicPool[0].Score
			outcome = types.RerankOutcomeFallbackTop1
		}
		if candidate != nil {
			admitted := *candidate
			admitted.Score = score
			admitted.Metadata = maps.Clone(candidate.Metadata)
			admitted.Metadata["model_score"] = fmt.Sprintf("%.4f", score)
			res.Results = []*types.SearchResult{&admitted}
			res.Diagnostics.Outcome = outcome
			res.Diagnostics.ResultCount = 1
			*diag = res.Diagnostics
			diag.ModelID = chatManage.RerankModelID
			pipelineInfo(ctx, "Rerank", "grounded_admitted_evidence", map[string]interface{}{
				"chunk_id": candidate.ID, "score": score, "threshold": diag.EffectiveThreshold, "outcome": outcome,
			})
		}
	}
	if rerank.NamedSourceCoverageFor(rerankModel) {
		if catalogService, ok := p.kbService.(interface {
			PrepareSourceCoverage(context.Context, []*types.SearchResult) error
		}); ok {
			if err := catalogService.PrepareSourceCoverage(ctx, chatManage.SearchResult); err != nil {
				// Never trust stale descriptors after authorization/catalog failure.
				for _, row := range chatManage.SearchResult {
					if row != nil {
						row.Metadata = maps.Clone(row.Metadata)
						delete(row.Metadata, reranking.SourceDescriptorMetadataKey)
					}
				}
				pipelineInfo(ctx, "Rerank", "source_catalog_unavailable", map[string]interface{}{"fallback": "ordinary_ranking"})
			}
		}
		matches := reranking.ResolveNamedSources(chatManage.Query, chatManage.SearchResult)
		anchors, missing := chooseSourceAnchors(res, matches)
		chatManage.SourceCoverageAnchorIDs = anchors
		positions := map[*types.SearchResult]int{}
		for i, row := range res.Results {
			if i < len(res.Indices) {
				positions[row] = res.Indices[i]
			}
		}
		res.Results = prioritizeSourceAnchors(res.Results, anchors)
		for i, row := range res.Results {
			if i < len(res.Indices) {
				res.Indices[i] = positions[row]
			}
		}
		res.Diagnostics.NamedSourceMatches = matches
		res.Diagnostics.SourceCoverageAnchorIDs = anchors
		res.Diagnostics.SourceCoverageMissingIDs = missing
		diag.NamedSourceMatches = matches
		diag.SourceCoverageAnchorIDs = anchors
		diag.SourceCoverageMissingIDs = missing
	}
	chatManage.RerankResult = res.Results
	if usesGroundedExtract(chatManage) {
		if len(publicPool) > 0 {
			for _, row := range publicEvidenceOutsideAnswerPrefix(res.Results, publicPool) {
				chatManage.GroundedSupplements = append(chatManage.GroundedSupplements, row)
				pipelineInfo(ctx, "Rerank", "grounded_public_evidence", map[string]interface{}{"chunk_id": row.ID, "score": row.Score})
			}
		} else {
			chatManage.GroundedSupplements = groundedSupplements(ctx, chatManage.Query, res)
		}
	}
	for i := 0; i < min(3, len(res.Scored)); i++ {
		pipelineInfo(ctx, "Rerank", "composite_top", map[string]interface{}{
			"rank":        i + 1,
			"chunk_id":    res.Scored[i].ID,
			"base_score":  res.Scored[i].Metadata["base_score"],
			"final_score": fmt.Sprintf("%.4f", res.Scored[i].Score),
		})
	}
	rerankSpan.Finish(buildRerankSpanOutput(res, chatManage), nil, nil)

	if len(chatManage.RerankResult) == 0 {
		pipelineWarn(ctx, "Rerank", "output", map[string]interface{}{
			"filtered_cnt": 0,
			"outcome":      diag.Outcome,
			"top_score":    diag.TopScore,
			"threshold":    diag.EffectiveThreshold,
		})
		return ErrSearchNothing
	}
	// Rerank drops candidates before FILTER_TOP_K ever runs: threshold
	// rejection, the MaxCandidates cap and the MMR top-k all hide passage
	// candidates that retrieval produced. Record the cut from the pool the
	// stage received so the prompt can say its passages are a subset, whether
	// or not FILTER_TOP_K finds anything left to cut.
	if dropped := len(chatManage.SearchResult) - len(chatManage.RerankResult); dropped > 0 {
		chatManage.RecordRetrievalCut(types.RetrievalStageRerank, len(chatManage.SearchResult))
		pipelineInfo(ctx, "Rerank", "truncation", map[string]interface{}{
			"stage":      types.RetrievalStageRerank,
			"candidates": len(chatManage.SearchResult),
			"kept":       len(chatManage.RerankResult),
			"dropped":    dropped,
		})
	}
	topCount := min(5, len(chatManage.RerankResult))
	topIDs := make([]string, 0, topCount)
	for _, result := range chatManage.RerankResult[:topCount] {
		topIDs = append(topIDs, result.ID)
	}
	pipelineInfo(ctx, "Rerank", "output", map[string]interface{}{
		"filtered_cnt":       len(chatManage.RerankResult),
		"outcome":            diag.Outcome,
		"top_five_chunk_ids": topIDs,
	})
	return next()
}

func stopGroundedRerank(ctx context.Context, diag *types.RerankDiagnostics) *PluginError {
	diag.ResultCount = 0
	pipelineWarn(ctx, "Rerank", "grounded_rerank_failed", map[string]interface{}{
		"outcome": diag.Outcome, "error": diag.Error,
	})
	return ErrRerank
}

// publicGroundedEvidencePool preserves the best five citation candidates for
// the opt-in public corpus. Scores rank candidates for inspection; they are
// not proof that a source covers every requested point. Keep the ordinary
// cutoff for searches and mixed-source collections.
func publicGroundedEvidencePool(res *reranking.Result) []*types.SearchResult {
	if res.Diagnostics.TopScore < reranking.DefaultFallbackMinScore ||
		len(res.ModelScores) == 0 || slices.ContainsFunc(res.Candidates, func(row *types.SearchResult) bool {
		return groundingSourceScope(row.Metadata) != "public_reference"
	}) {
		return nil
	}
	scores := slices.Clone(res.ModelScores)
	slices.SortStableFunc(scores, func(a, b rerank.RankResult) int {
		return cmp.Compare(b.RelevanceScore, a.RelevanceScore)
	})
	pool := make([]*types.SearchResult, 0, 5)
	for _, score := range scores[:min(len(scores), 5)] {
		candidate := res.Candidates[score.Index]
		if candidate.ChunkType != string(types.ChunkTypeText) || isPipelineWebReference(candidate) {
			continue
		}
		row := *candidate
		row.Score = score.RelevanceScore
		pool = append(pool, &row)
	}
	if len(pool) == 5 {
		if target := publicStatutoryReference(res.Candidates, scores); target != nil {
			pool[4] = target
		}
	}
	return pool
}

var publicStatutoryReferencePattern = regexp.MustCompile(`本(?:法|条例|规定|办法|细则)(第[一二三四五六七八九十百零〇两0-9]+条)(?:的)?规定`)
var publicStatutoryHeading = regexp.MustCompile(`^[\s　]*(?:\*\*)?(第[一二三四五六七八九十百零〇两0-9]+条)(?:\*\*)?[\s　]+`)

// Reserve the last grounded evidence slot for one uniquely identified
// provision explicitly referenced by the top public provision. The underlying
// scores, first four evidence slots, and ordinary retrieval order stay intact.
func publicStatutoryReference(candidates []*types.SearchResult, scores []rerank.RankResult) *types.SearchResult {
	first := candidates[scores[0].Index]
	if first.KnowledgeID == "" || first.ChunkType != string(types.ChunkTypeText) ||
		isPipelineWebReference(first) || !publicStatutoryHeading.MatchString(first.Content) {
		return nil
	}
	var clause string
	for _, match := range publicStatutoryReferencePattern.FindAllStringSubmatch(first.Content, -1) {
		if clause != "" && clause != match[1] {
			return nil
		}
		clause = match[1]
	}
	if clause == "" {
		return nil
	}
	var selected *types.SearchResult
	for rank, score := range scores[:min(len(scores), 20)] {
		row := candidates[score.Index]
		if row.ID == "" || row.ID == first.ID || row.KnowledgeID != first.KnowledgeID ||
			row.ChunkType != string(types.ChunkTypeText) || isPipelineWebReference(row) {
			continue
		}
		match := publicStatutoryHeading.FindStringSubmatch(row.Content)
		if len(match) != 2 || match[1] != clause {
			continue
		}
		if rank < 5 || selected != nil {
			return nil
		}
		copy := *row
		copy.Score = score.RelevanceScore
		selected = &copy
	}
	return selected
}

// The answer budget is smaller than the composite rerank result. A model
// top-five source outside the guaranteed answer prefix still needs a slot,
// even if it survived composite reranking.
func publicEvidenceOutsideAnswerPrefix(ranked, pool []*types.SearchResult) []*types.SearchResult {
	prefix := ranked[:min(len(ranked), maxGroundedEvidencePassages-len(pool))]
	return slices.DeleteFunc(slices.Clone(pool), func(row *types.SearchResult) bool {
		return slices.ContainsFunc(prefix, func(kept *types.SearchResult) bool { return kept.ID == row.ID })
	})
}

// groundedConsensusCandidate admits at most one explicitly marked public
// reference when both primary retrievers and the reranker select it first.
// The rerank threshold and every regular search result remain as scored.
func inspectGroundedConsensus(res *reranking.Result) (*types.SearchResult, float64, map[string]interface{}) {
	if res.Diagnostics.Outcome != types.RerankOutcomeAllBelowThreshold || len(res.ModelScores) < 2 {
		return nil, 0, nil
	}
	const minimumScore = 0.1
	const minimumLead = 0.08
	best, runnerUp := math.Inf(-1), math.Inf(-1)
	var candidate *types.SearchResult
	for _, score := range res.ModelScores {
		if math.IsNaN(score.RelevanceScore) || math.IsInf(score.RelevanceScore, 0) {
			return nil, 0, nil
		}
		if score.RelevanceScore > best {
			runnerUp = best
			best, candidate = score.RelevanceScore, res.Candidates[score.Index]
		} else {
			runnerUp = max(runnerUp, score.RelevanceScore)
		}
	}
	if candidate == nil {
		return nil, 0, nil
	}
	eligible := groundingSourceScope(candidate.Metadata) == "public_reference" &&
		candidate.ChunkType == string(types.ChunkTypeText) && !isPipelineWebReference(candidate)
	hasScore := best >= minimumScore
	hasLead := best-runnerUp >= minimumLead
	diagnostic := map[string]interface{}{
		"chunk_id": candidate.ID, "hybrid_top_consensus": candidate.HybridTopConsensus,
		"public_text": eligible, "top_score": best, "runner_up": runnerUp,
		"minimum_score": minimumScore, "minimum_lead": minimumLead,
		"score_passed": hasScore, "lead_passed": hasLead,
	}
	if !candidate.HybridTopConsensus || !eligible || !hasScore || !hasLead {
		return nil, 0, diagnostic
	}
	return candidate, best, diagnostic
}

// groundedSupplements reserves answer evidence for a source explicitly named
// in the question when one source took every passing slot. It leaves the core
// retrieval ranks and the no-evidence refusal threshold intact.
func groundedSupplements(ctx context.Context, query string, res *reranking.Result) []*types.SearchResult {
	if len(res.Results) == 0 || res.Diagnostics.Outcome != types.RerankOutcomeOK {
		return nil
	}
	primary := res.Results[0].KnowledgeID
	singleSource := !slices.ContainsFunc(res.Results, func(row *types.SearchResult) bool {
		return row.KnowledgeID != primary
	})
	terms := evidenceTitleTerms(query)
	var alternate string
	var supplements []*types.SearchResult
	for rank, score := range res.ModelScores[:min(16, len(res.ModelScores))] {
		candidate := res.Candidates[score.Index]
		if score.RelevanceScore >= res.Diagnostics.EffectiveThreshold ||
			candidate.ID == res.Results[0].ID || isPipelineWebReference(candidate) ||
			strings.TrimSpace(candidate.Content) == "" {
			continue
		}
		if singleSource && primary != "" && candidate.KnowledgeID != "" && candidate.KnowledgeID != primary {
			if alternate == "" && matchesEvidenceTitle(candidate, terms) {
				alternate = candidate.KnowledgeID
			}
			if candidate.KnowledgeID == alternate {
				pipelineInfo(ctx, "Rerank", "grounded_source_evidence", map[string]interface{}{
					"chunk_id": candidate.ID, "rank": rank + 1, "score": score.RelevanceScore,
				})
				supplements = append(supplements, candidate)
				if len(supplements) == 5 {
					break
				}
			}
		}
	}
	if len(supplements) == 0 && !singleSource {
		supplements = groundedComparisonSupplements(ctx, terms, res)
	}
	if len(supplements) == 0 && !singleSource {
		// A matching document can already have a passing hit on the wrong
		// topic. Allow up to two narrowly rejected hits to compete for answer
		// slots when their document has only one passing hit.
		counts := make(map[string]int)
		for _, row := range res.Results {
			counts[row.KnowledgeID]++
		}
		for _, score := range res.ModelScores[:min(8, len(res.ModelScores))] {
			row := res.Candidates[score.Index]
			// Restored context reduces the penalty of a broken leading word.
			// The longer scoring passage is only used for placement. Citation
			// and answer text still use the original indexed source.
			floor := res.Diagnostics.EffectiveThreshold * 0.8
			if res.RestoredLead[row.ID] {
				floor = min(floor, reranking.DefaultThreshold)
			}
			if row.KnowledgeID != "" && counts[row.KnowledgeID] == 1 &&
				score.RelevanceScore < res.Diagnostics.EffectiveThreshold &&
				score.RelevanceScore >= floor &&
				matchesEvidenceTitle(row, terms) && !isPipelineWebReference(row) {
				pipelineInfo(ctx, "Rerank", "grounded_source_near_threshold", map[string]interface{}{
					"chunk_id": row.ID, "score": score.RelevanceScore,
				})
				supplements = append(supplements, row)
				if len(supplements) == 2 {
					break
				}
			}
		}
	}
	if len(supplements) != 0 || len(res.Results) != 1 {
		return supplements
	}
	// Retain the existing one-passage fallback for a very thin passing list.
	for rank, score := range res.ModelScores[:min(3, len(res.ModelScores))] {
		candidate := res.Candidates[score.Index]
		if score.RelevanceScore >= res.Diagnostics.EffectiveThreshold ||
			candidate.ID == res.Results[0].ID || isPipelineWebReference(candidate) ||
			strings.TrimSpace(candidate.Content) == "" {
			continue
		}
		pipelineInfo(ctx, "Rerank", "grounded_supplement", map[string]interface{}{
			"chunk_id": candidate.ID, "rank": rank + 1, "score": score.RelevanceScore,
		})
		return []*types.SearchResult{candidate}
	}
	return nil
}

// When a question names multiple sources that already have passing passages,
// reserve room for one different, near-threshold passage per source. A
// passing passage can discuss an adjacent topic, so the number of hits from
// that source is not evidence that its part of the question is covered.
func groundedComparisonSupplements(ctx context.Context, queryTerms []string, res *reranking.Result) []*types.SearchResult {
	labels := make(map[string]string)
	passing := make(map[string]bool)
	sourceLabels := make(map[string]string)
	for _, row := range res.Results {
		passing[row.ID] = true
		title := firstPipelineTitle(row)
		terms := evidenceTitleTerms(strings.TrimSuffix(title, path.Ext(title)))
		if row.KnowledgeID == "" || len(terms) == 0 || len([]rune(terms[0])) < 4 || isPipelineWebReference(row) {
			continue
		}
		label, found := sourceLabels[row.KnowledgeID]
		if !found {
			label = comparisonSourceLabel(terms[0], row.KnowledgeID, queryTerms, res.Candidates)
			sourceLabels[row.KnowledgeID] = label
		}
		if label == "" {
			continue
		}
		if id, exists := labels[label]; exists && id != row.KnowledgeID {
			labels[label] = ""
		} else {
			labels[label] = row.KnowledgeID
		}
	}
	named := make(map[string]bool)
	for _, id := range labels {
		if id != "" {
			named[id] = true
		}
	}
	if len(named) < 2 {
		return nil
	}

	threshold := res.Diagnostics.EffectiveThreshold
	floor := threshold * 2 / 3
	var supplements []*types.SearchResult
	for rank, score := range res.ModelScores[:min(8, len(res.ModelScores))] {
		row := res.Candidates[score.Index]
		if !named[row.KnowledgeID] || passing[row.ID] || isPipelineWebReference(row) ||
			score.RelevanceScore < floor || score.RelevanceScore >= threshold ||
			strings.TrimSpace(row.Content) == "" {
			continue
		}
		pipelineInfo(ctx, "Rerank", "grounded_comparison_evidence", map[string]interface{}{
			"chunk_id": row.ID, "rank": rank + 1, "score": score.RelevanceScore, "floor": floor,
		})
		supplements = append(supplements, row)
		delete(named, row.KnowledgeID)
		if len(supplements) == 2 {
			break
		}
	}
	return supplements
}

// A file name may use a shortened source name. Accept the longer
// query token only when it also occurs as a full token in that source.
func comparisonSourceLabel(titleWord, document string, queryTerms []string, candidates []*types.SearchResult) string {
	if slices.Contains(queryTerms, titleWord) {
		return titleWord
	}
	if len([]rune(titleWord)) < 6 {
		return ""
	}
	for _, term := range queryTerms {
		if !strings.HasPrefix(term, titleWord) {
			continue
		}
		for _, candidate := range candidates {
			if candidate.KnowledgeID == document && slices.Contains(evidenceTitleTerms(candidate.Content), term) {
				return term
			}
		}
	}
	return ""
}

func evidenceTitleTerms(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) || unicode.Is(unicode.Han, r)
	})
}

func matchesEvidenceTitle(candidate *types.SearchResult, queryTerms []string) bool {
	title := firstPipelineTitle(candidate)
	switch ext := path.Ext(title); ext {
	case ".html", ".htm", ".md", ".txt", ".pdf", ".docx":
		title = strings.TrimSuffix(title, ext)
	}
	terms := evidenceTitleTerms(title)
	if len(terms) == 0 || (len(terms) == 1 && len([]rune(terms[0])) < 4) {
		return false
	}
	for _, term := range terms {
		if !slices.Contains(queryTerms, term) {
			return false
		}
	}
	return true
}

func buildRerankSpanOutput(res *reranking.Result, chatManage *types.ChatManage) map[string]interface{} {
	candidates, passages, modelScores := res.Candidates, res.Passages, res.ModelScores
	modelRows := make([]map[string]interface{}, 0, len(modelScores))
	for i, rr := range modelScores {
		row := map[string]interface{}{
			"rank":        i + 1,
			"index":       rr.Index,
			"model_score": rr.RelevanceScore,
		}
		if rr.Index >= 0 && rr.Index < len(candidates) {
			row["chunk_id"] = candidates[rr.Index].ID
			row["knowledge_id"] = candidates[rr.Index].KnowledgeID
			row["knowledge_title"] = candidates[rr.Index].KnowledgeTitle
			row["match_type"] = candidates[rr.Index].MatchType
			row["retrieval_score"] = candidates[rr.Index].Score
			if rr.Index < len(passages) {
				row["preview"] = langfuse.TruncateRunes(passages[rr.Index], 160)
			}
		}
		modelRows = append(modelRows, row)
	}

	out := map[string]interface{}{
		"candidate_count":     len(candidates),
		"model_result_count":  len(modelScores),
		"composite_count":     len(res.Scored),
		"final_count":         len(res.Results),
		"threshold":           chatManage.RerankThreshold,
		"effective_threshold": res.Diagnostics.EffectiveThreshold,
		"rerank_top_k":        chatManage.RerankTopK,
		"outcome":             res.Diagnostics.Outcome,
		"threshold_degraded":  res.Diagnostics.Outcome == types.RerankOutcomeThresholdDegraded,
		"passages_preview":    langfuse.SummarizePassagePreviews(candidates, passages, 25),
		"model_scores":        langfuse.SummarizeRankScores(modelRows, 50),
		"composite_results":   langfuse.SummarizeSearchResults(res.Scored, 25),
		"final_results":       langfuse.SummarizeSearchResults(res.Results, 25),
	}
	if res.Diagnostics.ScoreThresholdBypassed {
		out["score_policy"] = res.Diagnostics.ScorePolicy
		out["score_threshold_bypassed"] = true
	}
	if len(res.Diagnostics.NamedSourceMatches) > 0 {
		out["named_source_matches"] = res.Diagnostics.NamedSourceMatches
		out["source_coverage_anchors"] = res.Diagnostics.SourceCoverageAnchorIDs
		out["source_coverage_missing"] = res.Diagnostics.SourceCoverageMissingIDs
	}
	if len(modelScores) > 50 {
		out["model_scores_truncated"] = len(modelScores) - 50
	}
	return out
}

// skipDisabledGeneratedQuestions applies the live question-generation switch
// to passages that were added after hybrid search, such as graph hits.
func (p *PluginRerank) skipDisabledGeneratedQuestions(ctx context.Context, results []*types.SearchResult) {
	if p.kbService == nil || len(results) == 0 {
		return
	}
	ids := types.SearchResultKnowledgeBaseIDs(results)
	if len(ids) == 0 {
		return
	}
	kbs, err := p.kbService.GetKnowledgeBasesByIDsOnly(ctx, ids)
	if err != nil {
		pipelineWarn(ctx, "Rerank", "question_generation_lookup", map[string]interface{}{
			"error": err.Error(),
		})
		return
	}
	types.ApplySkipGeneratedQuestions(results, types.QuestionGenerationOffIDs(kbs))
}

func logRerankInputScoreSample(ctx context.Context, results []*types.SearchResult) {
	const maxLogRows = 8
	limit := min(maxLogRows, len(results))
	for i := 0; i < limit; i++ {
		sr := results[i]
		pipelineInfo(ctx, "Rerank", "input_score", map[string]interface{}{
			"index":      i,
			"chunk_id":   sr.ID,
			"score":      fmt.Sprintf("%.4f", sr.Score),
			"match_type": sr.MatchType,
		})
	}
	if len(results) > limit {
		pipelineInfo(ctx, "Rerank", "input_score_summary", map[string]interface{}{
			"total":     len(results),
			"logged":    limit,
			"truncated": len(results) - limit,
		})
	}
}
