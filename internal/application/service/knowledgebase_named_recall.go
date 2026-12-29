package service

import (
	"context"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
)

var quotedSourceName = regexp.MustCompile(`《([^》]+)》`)

// Resolve against the entire authorized published catalog, never only the
// already truncated hits. Ambiguous quoted names do not become hard filters.
func namedRecallSources(query string, documents []*types.Knowledge) []string {
	// Documentation identity may be clearer in its publisher URL than in a
	// localized page title. Add publisher-derived aliases, never task labels.
	copyDocs := make([]*types.Knowledge, 0, len(documents))
	modules := map[string]string{}
	for _, d := range documents {
		copy := *d
		copy.Title = strings.Split(d.Title, "_")[0]
		source := d.Source
		if source == "" {
			source = d.GetMetadata()["source_url"]
		}
		u, _ := url.Parse(source)
		if u != nil && u.Hostname() == "docs.python.org" && strings.Contains(u.Path, "/library/") {
			module := strings.TrimSuffix(path.Base(u.Path), ".html")
			copy.FileName = "Python " + module + ".html"
			modules[d.ID] = module
		}
		copyDocs = append(copyDocs, &copy)
	}
	catalog := reranking.BuildSourceCatalog(copyDocs)
	rows := make([]*types.SearchResult, 0, len(catalog))
	for id, d := range catalog {
		raw, _ := json.Marshal(d)
		rows = append(rows, &types.SearchResult{ID: id, KnowledgeID: id, Metadata: map[string]string{reranking.SourceDescriptorMetadataKey: string(raw)}})
	}
	found := map[string]bool{}
	for _, m := range reranking.ResolveNamedSources(query, rows) {
		if m.MatchedBy == "exact_alias" {
			found[m.KnowledgeID] = true
		}
	}
	for _, m := range quotedSourceName.FindAllStringSubmatch(query, -1) {
		name := strings.TrimSpace(m[1])
		if len([]rune(name)) < 3 {
			continue
		}
		owners := []string{}
		for _, d := range documents {
			if strings.Contains(d.Title, name) || strings.Contains(d.FileName, name) {
				owners = append(owners, d.ID)
			}
		}
		if len(owners) == 1 {
			found[owners[0]] = true
		} else if len(owners) > 1 {
			for _, id := range owners {
				delete(found, id)
			}
		}
	}
	moduleOwners := map[string][]string{}
	for id, module := range modules {
		moduleOwners[module] = append(moduleOwners[module], id)
	}
	for module, owners := range moduleOwners {
		pattern := regexp.MustCompile(`(?i)\bPython\s+` + regexp.QuoteMeta(module) + `(?:[^a-zA-Z0-9_.]|$)`)
		for _, id := range owners {
			delete(found, id)
		}
		if len(owners) == 1 && pattern.MatchString(query) {
			found[owners[0]] = true
		}
	}
	ids := make([]string, 0, len(found))
	for id := range found {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Reserve equal per-source slots from the existing fused pools, then fill
// unused slots from the global order. Scores are not added across scoped pools.
func interleaveNamedRecall(global []*types.IndexWithScore, scoped [][]*types.IndexWithScore, limit int) []*types.IndexWithScore {
	if limit <= 0 || len(scoped) < 2 {
		return global
	}
	out := make([]*types.IndexWithScore, 0, limit)
	seen := map[string]bool{}
	add := func(hit *types.IndexWithScore) {
		if hit != nil && !seen[hit.ChunkID] && len(out) < limit {
			seen[hit.ChunkID] = true
			out = append(out, hit)
		}
	}
	quota := limit / len(scoped)
	for rank := 0; rank < quota; rank++ {
		for _, pool := range scoped {
			if rank < len(pool) {
				add(pool[rank])
			}
		}
	}
	for _, hit := range global {
		add(hit)
	}
	return out
}

func (s *knowledgeBaseService) coverNamedRecall(ctx context.Context, kbs []*types.KnowledgeBase, params types.SearchParams, global []*types.IndexWithScore) []*types.IndexWithScore {
	if len(params.KnowledgeIDs) > 0 || len(params.TagIDs) > 0 || len(params.ScopeTagIDs) > 0 {
		return global
	}
	refresher, ok := s.kgRepo.(interface {
		RefreshSourceCatalog(context.Context, uint64, string) ([]*types.Knowledge, error)
	})
	if !ok {
		return global
	}
	var documents []*types.Knowledge
	published := map[string]bool{}
	for _, kb := range kbs {
		rows, err := refresher.RefreshSourceCatalog(ctx, kb.TenantID, kb.ID)
		if err != nil {
			return global
		}
		for _, d := range rows {
			documents = append(documents, d)
			published[d.ID] = d.EnableStatus == "enabled" && d.ParseStatus == types.ParseStatusCompleted
		}
	}
	ids := namedRecallSources(params.QueryText, documents)
	for _, id := range ids {
		if !published[id] {
			return global
		}
	}
	// Bounded fanout. If the request names more documents than can be covered
	// meaningfully, retain the ordinary path rather than selecting arbitrary IDs.
	if len(ids) < 2 || len(ids) > 4 || len(ids) > params.MatchCount {
		return global
	}
	pools := make([][]*types.IndexWithScore, 0, len(ids))
	for _, id := range ids {
		part := params
		part.KnowledgeIDs = []string{id}
		// The unchanged original query and its embedding feed BOTH retrievers.
		pool, err := s.hybridSearchCandidates(ctx, kbs[0].ID, part)
		if err != nil {
			return global
		}
		pools = append(pools, pool)
	}
	return interleaveNamedRecall(global, pools, params.MatchCount)
}
