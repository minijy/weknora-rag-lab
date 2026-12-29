package reranking

import (
	"context"
	"errors"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/types"
	"testing"
)

type policyReranker struct {
	*stubReranker
	policy rerank.ScorePolicy
}

func (p *policyReranker) RerankScorePolicy() rerank.ScorePolicy { return p.policy }
func TestRankingOnlyPolicyRetainsLowScoresWithoutChangingWeightsOrBudget(t *testing.T) {
	ctx := context.Background()
	rows := []*types.SearchResult{{ID: "one", Content: "evidence one", Score: 0.8}, {ID: "two", Content: "evidence two", Score: 0.6}}
	opts := Options{Threshold: 0.3, FallbackMinScore: 0.15, TopK: 30, MaxCandidates: 30}
	legacy := Rerank(ctx, &stubReranker{scores: []float64{0.09, 0.01}}, "question", rows, opts)
	if len(legacy.Results) != 0 || legacy.Diagnostics.ScoreThresholdBypassed {
		t.Fatal("legacy default changed")
	}
	model := &policyReranker{stubReranker: &stubReranker{scores: []float64{0.09, 0.01}}, policy: rerank.ScorePolicyRankingOnly}
	got := Rerank(ctx, model, "question", rows, opts)
	if len(got.Results) != 2 || !got.Diagnostics.ScoreThresholdBypassed || got.Diagnostics.Threshold != 0.3 || got.Diagnostics.ScorePolicy != "ranking_only" {
		t.Fatalf("explicit policy not honored: %+v", got.Diagnostics)
	}
	for i, row := range got.Results {
		want := CompositeScore(rows[i], []float64{0.09, 0.01}[i], rows[i].Score)
		if row.Score != want {
			t.Fatalf("weights changed: %v != %v", row.Score, want)
		}
	}
	if len(got.Candidates) != 2 || model.calls != 1 || rows[0].Score != 0.8 || rows[0].Metadata != nil {
		t.Fatal("budget/input mutated")
	}
	obs := summarizeSelection(rows, got, opts, nil)
	if obs["score_policy"] != "ranking_only" || obs["score_threshold_bypassed"] != true {
		t.Fatal("threshold bypass hidden from diagnostics")
	}
}
func TestRankingOnlyDoesNotOverrideCapsOrModelErrors(t *testing.T) {
	rows := []*types.SearchResult{{ID: "a", Content: "alpha", Score: 0.9}, {ID: "b", Content: "beta", Score: 0.8}, {ID: "c", Content: "gamma", Score: 0.7}}
	opts := Options{Threshold: 0.3, TopK: 1, MaxCandidates: 2}
	model := &policyReranker{stubReranker: &stubReranker{scores: []float64{0.01, 0.02}}, policy: rerank.ScorePolicyRankingOnly}
	result := Rerank(context.Background(), model, "q", rows, opts)
	if len(result.Candidates) != 2 || len(result.Results) != 1 {
		t.Fatal("candidate or output cap bypassed")
	}
	model.err = errors.New("model unavailable")
	result = Rerank(context.Background(), model, "q", rows, opts)
	if result.Diagnostics.Outcome != types.RerankOutcomeModelError || result.Diagnostics.ScoreThresholdBypassed {
		t.Fatal("model error treated as successful admission")
	}
}
