package service

import (
	"strings"

	"github.com/Tencent/WeKnora/internal/searchutil"
	"github.com/Tencent/WeKnora/internal/types"
)

// Preserve at most one requested field per anchored document and field path.
// The first result in each list is the strongest hit for that channel. Only
// documents seen near the top of an original channel can seed supplements.
func markJSONFieldSupplements(query string, pool []*types.IndexWithScore, vectors, keywords [][]*types.IndexWithScore) {
	fields := searchutil.RequestedJSONFields(query)
	if len(fields) == 0 {
		return
	}
	const anchorDepth, maxDocuments, maxSupplements = 12, 2, 6
	anchors := make(map[string]bool)
	for rank := range anchorDepth {
		for _, lists := range [][][]*types.IndexWithScore{vectors, keywords} {
			for _, list := range lists {
				if rank >= len(list) || len(anchors) >= maxDocuments {
					continue
				}
				hit := list[rank]
				title, _, _ := strings.Cut(hit.Content, "\n")
				if hit.KnowledgeID != "" && strings.HasSuffix(strings.ToLower(title), ".json") {
					anchors[hit.KnowledgeID] = true
				}
			}
		}
	}
	seen := make(map[[2]string]bool)
	for _, hit := range pool {
		if !anchors[hit.KnowledgeID] {
			continue
		}
		_, body, _ := strings.Cut(hit.Content, "\n")
		header, _, _ := strings.Cut(body, "\n")
		field, ok := strings.CutPrefix(header, "JSON path: /")
		if !ok {
			continue
		}
		key := [2]string{hit.KnowledgeID, field}
		for _, requested := range fields {
			if requested == field && !seen[key] {
				seen[key] = true
				hit.JSONFieldSupplement = true
				break
			}
		}
		if len(seen) >= maxSupplements {
			break
		}
	}
}
