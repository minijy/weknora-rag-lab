package service

import (
	"context"
	"fmt"
	"maps"

	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
)

// PrepareSourceCoverage runs only for an explicitly opted-in reranker. It first
// reuses the normal shared-KB authorization path. Catalog ambiguity is checked
// across all documents in the authorized KBs, not the thirty retrieved hits.
func (s *knowledgeBaseService) PrepareSourceCoverage(ctx context.Context, candidates []*types.SearchResult) error {
	refresher, ok := s.kgRepo.(interface {
		RefreshSourceCatalog(context.Context, uint64, string) ([]*types.Knowledge, error)
	})
	if !ok {
		return fmt.Errorf("repository does not support source catalogs")
	}
	ids := []string{}
	for _, r := range candidates {
		if r != nil {
			ids = append(ids, r.KnowledgeID)
		}
	}
	allowed, err := s.fetchKnowledgeDataWithShared(ctx, types.MustTenantIDFromContext(ctx), ids)
	if err != nil {
		return err
	}
	type scope struct {
		tenant uint64
		kb     string
	}
	scopes := map[scope]bool{}
	for _, r := range candidates {
		if r == nil {
			return fmt.Errorf("missing source candidate")
		}
		k := allowed[r.KnowledgeID]
		if k == nil || k.KnowledgeBaseID != r.KnowledgeBaseID {
			return fmt.Errorf("source candidate not authorized")
		}
		scopes[scope{k.TenantID, k.KnowledgeBaseID}] = true
	}
	all := []*types.Knowledge{}
	for sc := range scopes {
		rows, err := refresher.RefreshSourceCatalog(ctx, sc.tenant, sc.kb)
		if err != nil {
			return err
		}
		all = append(all, rows...)
	}
	// Combine epochs across explicitly authorized KBs for this request. Stored
	// per-KB epochs remain useful independently; cross-KB aliases are rechecked.
	catalog := reranking.BuildSourceCatalog(all)
	metadata := map[string]string{}
	for _, r := range candidates {
		k := &types.Knowledge{}
		d, ok := catalog[r.KnowledgeID]
		if !ok {
			return fmt.Errorf("source catalog changed during retrieval")
		}
		if err := reranking.SetSourceDescriptor(k, d); err != nil {
			return err
		}
		metadata[r.ID] = k.GetMetadata()[reranking.SourceDescriptorMetadataKey]
	}
	for _, r := range candidates {
		r.Metadata = maps.Clone(r.Metadata)
		if r.Metadata == nil {
			r.Metadata = map[string]string{}
		}
		r.Metadata[reranking.SourceDescriptorMetadataKey] = metadata[r.ID]
	}
	return nil
}
