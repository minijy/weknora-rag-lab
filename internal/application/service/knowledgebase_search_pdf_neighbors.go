package service

import (
	"context"
	"slices"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// A PDF continuation can contain the outcome of a highly relevant passage even
// when it has few of the query terms. Send it to the same rerank request under
// its own citation identity. A continuation has no primary similarity score.
func (s *knowledgeBaseService) appendPublicPDFNeighbors(
	ctx context.Context,
	primary []*types.SearchResult,
	anchors []*types.Chunk,
	knowledge map[string]*types.Knowledge,
) []*types.SearchResult {
	const maxNeighbors = 12
	const maxPerDocument = 4
	if slices.ContainsFunc(primary, func(row *types.SearchResult) bool {
		return row.Metadata["grounding_scope"] != "public_reference"
	}) {
		return primary
	}
	type link struct {
		id        string
		anchor    *types.Chunk
		direction int
	}
	seen := make(map[string]bool, len(primary))
	for _, row := range primary {
		seen[row.ID] = true
	}
	var links []link
	var ids []string
	for _, anchor := range anchors {
		doc := knowledge[anchor.KnowledgeID]
		if doc == nil || doc.FileType != "pdf" || doc.ParseStatus != types.ParseStatusCompleted ||
			doc.EnableStatus != "enabled" ||
			doc.GetMetadata()["grounding_scope"] != "public_reference" ||
			anchor.ChunkType != types.ChunkTypeText || !hasPDFSource(anchor, doc.FileHash) {
			continue
		}
		for offset, id := range []string{anchor.PreChunkID, anchor.NextChunkID} {
			if id != "" && !seen[id] {
				seen[id] = true
				links = append(links, link{id: id, anchor: anchor, direction: 2*offset - 1})
				ids = append(ids, id)
			}
		}
	}
	if len(ids) == 0 {
		return primary
	}
	chunks, err := s.listChunksByIDWithShared(ctx, types.MustTenantIDFromContext(ctx), ids)
	if err != nil {
		logger.Warnf(ctx, "Could not load PDF rerank neighbors: %v", err)
		return primary
	}
	byID := make(map[string]*types.Chunk, len(chunks))
	for _, chunk := range chunks {
		byID[chunk.ID] = chunk
	}
	perDocument := make(map[string]int)
	n := 0
	for _, row := range links {
		anchor, neighbor := row.anchor, byID[row.id]
		doc := knowledge[anchor.KnowledgeID]
		if perDocument[anchor.KnowledgeID] >= maxPerDocument ||
			!s.isSearchableChunk(neighbor) || neighbor.ChunkType != types.ChunkTypeText ||
			neighbor.TenantID != anchor.TenantID || neighbor.KnowledgeID != anchor.KnowledgeID ||
			neighbor.KnowledgeBaseID != anchor.KnowledgeBaseID ||
			neighbor.TagID != anchor.TagID ||
			neighbor.ChunkIndex != anchor.ChunkIndex+row.direction ||
			!hasPDFSource(neighbor, doc.FileHash) {
			continue
		}
		primary = append(primary, s.buildSearchResult(neighbor, doc, 0, types.MatchTypeNearByChunk, ""))
		perDocument[anchor.KnowledgeID]++
		n++
		if n == maxNeighbors {
			break
		}
	}
	if n > 0 {
		logger.Infof(ctx, "Added %d same-source PDF neighbors to reranking", n)
	}
	return primary
}

func hasPDFSource(chunk *types.Chunk, hash string) bool {
	return hash != "" && slices.ContainsFunc(chunk.SourceLocators, func(locator types.SourceLocator) bool {
		return locator.Type == types.SourceLocatorPDF && locator.Page > 0 && locator.SourceHash == hash
	})
}
