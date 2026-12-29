package chatpipeline

import (
	"context"
	"os"
	"strconv"
	"sync"

	"github.com/Tencent/WeKnora/internal/agent/token"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	ragContextMaxTokens   = 4000
	ragContextMaxPassages = 20
)

var ragContextTokenizer = sync.OnceValues(token.NewEstimator)

// Retrieval candidate limits and generation context capacity are different
// contracts. Keep existing deployments unchanged unless the operator explicitly
// allocates more context. These limits apply to verified, independently citable
// sources (including existing neighbour expansion), not additional retrieval.
func ordinaryRAGContextLimits() (int, int) {
	positive := func(key string, fallback int) int {
		n, err := strconv.Atoi(os.Getenv(key))
		if err != nil || n <= 0 {
			return fallback
		}
		return n
	}
	return positive("RAG_CONTEXT_MAX_TOKENS", ragContextMaxTokens),
		positive("RAG_CONTEXT_MAX_PASSAGES", ragContextMaxPassages)
}

// budgetRAGContext keeps ranked groups when they fit. Oversize expansions are
// admitted as whole, independently citable source chunks, with the ranked anchor
// first. A group that cannot fit must not discard later affordable evidence.
// No source body is truncated or relabelled as another source's evidence.
func budgetRAGContext(ctx context.Context, manage *types.ChatManage, maxTokens, maxPassages int) {
	ordered := orderedMergedReferences(manage)
	expanded := expandCitationSources(ordered)
	estimator, _ := ragContextTokenizer()
	seen := make(map[string]bool, len(expanded))
	costs := make(map[string]int, len(expanded))
	cost := func(source *types.SearchResult) int {
		if n, ok := costs[source.ID]; ok {
			return n
		}
		body := source.Content
		if !isPipelineWebReference(source) {
			body = getEnrichedPassageForChat(ctx, source)
		}
		n := len(body)
		if estimator != nil {
			n = estimator.EstimateString(body)
		}
		costs[source.ID] = n
		return n
	}
	// A merged representative retains document order, while its score may
	// come from any member. Only the immutable original hit order identifies
	// the real ranked anchor. Never resurrect unverified source bytes here.
	ranked := manage.RerankResult
	if len(ranked) == 0 {
		ranked = manage.SearchResult
	}
	ranked = prioritizeSourceAnchors(ranked, manage.SourceCoverageAnchorIDs)
	ranks := make(map[string]int, len(ranked))
	for i, hit := range ranked {
		if hit != nil {
			if _, exists := ranks[hit.ID]; !exists {
				ranks[hit.ID] = i
			}
		}
	}
	kept := make([]*types.SearchResult, 0, len(ordered))
	tokens := 0
	changed := false
	for _, result := range ordered {
		group := expandCitationSources([]*types.SearchResult{result})
		count, groupTokens := 0, 0
		for _, source := range group {
			if !seen[source.ID] {
				count++
				groupTokens += cost(source)
			}
		}
		if count == 0 {
			changed = true
			continue
		}
		if len(seen)+count <= maxPassages && tokens+groupTokens <= maxTokens {
			kept = append(kept, result)
			tokens += groupTokens
			for _, source := range group {
				seen[source.ID] = true
			}
			continue
		}
		changed = true
		anchorID, best := result.ID, len(ranked)
		for _, source := range group {
			if rank, ok := ranks[source.ID]; ok && rank < best {
				anchorID, best = source.ID, rank
			}
		}
		sources := make([]*types.SearchResult, 0, len(group))
		for _, source := range group {
			if source.ID == anchorID {
				sources = append(sources, source)
			}
		}
		for _, source := range group {
			if source.ID != anchorID {
				sources = append(sources, source)
			}
		}
		for _, source := range sources {
			if seen[source.ID] {
				continue
			}
			n := cost(source)
			if len(seen)+1 > maxPassages || tokens+n > maxTokens {
				continue
			}
			kept = append(kept, source)
			seen[source.ID] = true
			tokens += n
		}
	}
	if changed {
		manage.RecordRetrievalCut(types.RetrievalStageContextBudget, len(expanded))
		manage.MergeResult = kept
	}
	pipelineInfo(ctx, "ContextBudget", "allocation", map[string]interface{}{
		"ranked_candidate_count": len(ranked),
		"source_count_before":    len(expanded),
		"source_count_after":     len(seen),
		"source_limit":           maxPassages,
		"body_tokens_used":       tokens,
		"body_token_limit":       maxTokens,
	})
}
