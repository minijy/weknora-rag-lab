package chatpipeline

import (
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	"sort"
)

// chooseSourceAnchors preserves one best model-scored retained passage for
// each confirmed source. It neither adds candidates nor alters their scores.
func chooseSourceAnchors(res *reranking.Result, matches []types.NamedSourceMatch) ([]string, []string) {
	if len(matches) < 2 {
		return nil, nil
	}
	raw := map[string]float64{}
	for _, s := range res.ModelScores {
		if s.Index >= 0 && s.Index < len(res.Candidates) {
			raw[res.Candidates[s.Index].ID] = s.RelevanceScore
		}
	}
	chosen := map[string]bool{}
	missing := []string{}
	for _, m := range matches {
		best := -1
		for i, row := range res.Results {
			if row.KnowledgeID != m.KnowledgeID {
				continue
			}
			if best < 0 || raw[row.ID] > raw[res.Results[best].ID] {
				best = i
			}
		}
		if best < 0 {
			missing = append(missing, m.KnowledgeID)
		} else {
			chosen[res.Results[best].ID] = true
		}
	}
	anchors := []string{}
	for _, row := range res.Results {
		if chosen[row.ID] {
			anchors = append(anchors, row.ID)
		}
	}
	return anchors, missing
}

// prioritizeSourceAnchors keeps request-local anchors through merge/filter.
// A merged group qualifies only if it contains the same verified source ID.
func prioritizeSourceAnchors(rows []*types.SearchResult, anchors []string) []*types.SearchResult {
	if len(anchors) < 2 || len(rows) < 2 {
		return rows
	}
	priority := map[string]int{}
	for i, id := range anchors {
		priority[id] = i
	}
	rank := func(row *types.SearchResult) int {
		best := len(anchors)
		if i, ok := priority[row.ID]; ok {
			best = i
		}
		for _, source := range expandCitationSources([]*types.SearchResult{row}) {
			if i, ok := priority[source.ID]; ok && i < best {
				best = i
			}
		}
		return best
	}
	result := append([]*types.SearchResult(nil), rows...)
	sort.SliceStable(result, func(i, j int) bool { return rank(result[i]) < rank(result[j]) })
	return result
}
