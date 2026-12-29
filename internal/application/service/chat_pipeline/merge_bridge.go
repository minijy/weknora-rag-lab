package chatpipeline

import (
	"context"
	"maps"
	"sort"

	"github.com/Tencent/WeKnora/internal/types"
)

// fillSingleChunkGaps restores only a single omitted segment bounded by two
// current, authorized hits. It is context expansion, never a recalled/reranked
// candidate. Reciprocal links, same document/parent, enabled state and revisions
// are checked; no recursive expansion and no query-dependent rules.
func (p *PluginMerge) fillSingleChunkGaps(ctx context.Context, results []*types.SearchResult) []*types.SearchResult {
	if p.chunkRepo == nil || len(results) < 2 {
		return results
	}
	hits := map[string]*types.SearchResult{}
	ids := []string{}
	for _, r := range results {
		if r != nil && r.ID != "" && r.ChunkType == types.ChunkTypeText {
			hits[r.ID] = r
			ids = append(ids, r.ID)
		}
	}
	if len(ids) < 2 {
		return results
	}
	sort.Strings(ids)
	bases, err := p.chunkRepo.ListChunksByIDOnly(ctx, ids)
	if err != nil {
		return results
	}
	current := map[string]*types.Chunk{}
	lefts := map[string]*types.Chunk{}
	rights := map[string]*types.Chunk{}
	for _, c := range bases {
		r := hits[c.ID]
		if r == nil || !c.IsEnabled || c.ContentRevision != r.ContentRevision || c.KnowledgeID != r.KnowledgeID || c.Content != r.Content {
			continue
		}
		current[c.ID] = c
		if c.NextChunkID != "" {
			lefts[c.NextChunkID] = c
		}
		if c.PreChunkID != "" {
			rights[c.PreChunkID] = c
		}
	}
	gaps := []string{}
	for id, left := range lefts {
		right := rights[id]
		if right != nil && hits[id] == nil && left.KnowledgeID == right.KnowledgeID && left.ParentChunkID == right.ParentChunkID && right.ChunkIndex == left.ChunkIndex+2 {
			gaps = append(gaps, id)
		}
	}
	if len(gaps) == 0 {
		return results
	}
	sort.Strings(gaps)
	bridges, err := p.chunkRepo.ListChunksByIDOnly(ctx, gaps)
	if err != nil {
		return results
	}
	out := append([]*types.SearchResult(nil), results...)
	for _, c := range bridges {
		left, right := lefts[c.ID], rights[c.ID]
		if left == nil || right == nil || current[left.ID] == nil || current[right.ID] == nil || !c.IsEnabled || c.Content == "" || c.ChunkType != types.ChunkTypeText || c.KnowledgeID != left.KnowledgeID || c.ParentChunkID != left.ParentChunkID || c.PreChunkID != left.ID || c.NextChunkID != right.ID || c.ChunkIndex != left.ChunkIndex+1 {
			continue
		}
		copy := *hits[left.ID]
		copy.ID = c.ID
		copy.Content = c.Content
		copy.ContentRevision = c.ContentRevision
		copy.ChunkIndex = c.ChunkIndex
		copy.StartAt = c.StartAt
		copy.EndAt = c.EndAt
		copy.ParentChunkID = c.ParentChunkID
		copy.Score = min(hits[left.ID].Score, hits[right.ID].Score)
		copy.MatchType = types.MatchTypeNearByChunk
		copy.VectorScore = 0
		copy.HybridTopConsensus = false
		copy.Seq = c.ChunkIndex
		copy.ImageInfo = c.ImageInfo
		copy.MatchedImages = nil
		copy.EvidenceHandles = nil
		copy.ChunkMetadata = c.Metadata
		copy.SubChunkID = nil
		copy.CitationSources = nil
		copy.ContextHeader = ""
		copy.Metadata = maps.Clone(copy.Metadata)
		if copy.Metadata == nil {
			copy.Metadata = map[string]string{}
		}
		copy.Metadata["context_single_gap"] = "true"
		out = append(out, &copy)
	}
	return out
}
