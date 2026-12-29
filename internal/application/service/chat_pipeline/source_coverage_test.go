package chatpipeline

import (
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	"testing"
)

func TestSourceAnchorsPreserveScoresCandidatesAndSurviveMergeGroups(t *testing.T) {
	a := &types.SearchResult{ID: "a", KnowledgeID: "first", Score: .9}
	b := &types.SearchResult{ID: "b", KnowledgeID: "first", Score: .8}
	c := &types.SearchResult{ID: "c", KnowledgeID: "second", Score: .2}
	res := &reranking.Result{Candidates: []*types.SearchResult{a, b, c}, Results: []*types.SearchResult{a, b, c}, Indices: []int{0, 1, 2}, ModelScores: []rerank.RankResult{{Index: 0, RelevanceScore: .9}, {Index: 1, RelevanceScore: .8}, {Index: 2, RelevanceScore: .01}}}
	matches := []types.NamedSourceMatch{{KnowledgeID: "first"}, {KnowledgeID: "second"}}
	anchors, missing := chooseSourceAnchors(res, matches)
	if len(anchors) != 2 || len(missing) != 0 {
		t.Fatal("anchors incomplete")
	}
	rows := prioritizeSourceAnchors(res.Results, anchors)
	if len(rows) != 3 || rows[0] != a || rows[1] != c || c.Score != .2 || res.Results[1] != b {
		t.Fatal("selection changed scores, inputs or budget")
	}
	group := &types.SearchResult{ID: "merged", KnowledgeID: "second", CitationSources: []*types.SearchResult{c}}
	rows = prioritizeSourceAnchors([]*types.SearchResult{a, b, group}, anchors)
	if rows[1] != group {
		t.Fatal("merge/filter lost required source")
	}
	anchors, missing = chooseSourceAnchors(&reranking.Result{Candidates: res.Candidates, Results: []*types.SearchResult{a}, ModelScores: res.ModelScores}, matches)
	if len(anchors) != 1 || len(missing) != 1 {
		t.Fatal("missing retained source not reported")
	}
	if len(prioritizeSourceAnchors([]*types.SearchResult{a}, anchors)) != 1 {
		t.Fatal("coverage expanded candidates")
	}
}
