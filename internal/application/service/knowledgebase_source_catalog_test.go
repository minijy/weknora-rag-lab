package service

import (
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSourceCatalogProductionRefreshPersistsAndRejectsUntrustedCandidates(t *testing.T) {
	svc, db := newKnowledgeSharedAccessService(t, nil)
	search := &knowledgeBaseService{kgRepo: svc.repo}
	for _, id := range []string{"a", "b"} {
		seedKnowledge(t, db, &types.Knowledge{ID: id, TenantID: 1, KnowledgeBaseID: "kb", Type: "file", Title: "Duplicated Act", FileName: id + ".html", Source: "https://example.gov.cn/2030/42", ParseStatus: types.ParseStatusCompleted, Metadata: types.JSON(`{"keep":"yes"}`)})
	}
	rows := []*types.SearchResult{{ID: "hit", KnowledgeID: "a", KnowledgeBaseID: "kb", Content: "original", Score: .42}}
	require.NoError(t, search.PrepareSourceCoverage(newSharedAccessContext(), rows))
	require.Empty(t, reranking.ResolveNamedSources("Duplicated Act", rows), "unretrieved b must block ambiguous alias")
	require.Equal(t, "original", rows[0].Content)
	require.Equal(t, .42, rows[0].Score)
	var stored types.Knowledge
	require.NoError(t, db.First(&stored, "id = ?", "a").Error)
	require.Equal(t, "yes", stored.GetMetadata()["keep"])
	require.NotEmpty(t, stored.GetMetadata()[reranking.SourceDescriptorMetadataKey])
	// An invalid later row must roll back earlier descriptor writes.
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", "b").UpdateColumn("metadata", types.JSON(`[]`)).Error)
	snapshot := string(stored.Metadata)
	require.Error(t, search.PrepareSourceCoverage(newSharedAccessContext(), rows))
	require.NoError(t, db.First(&stored, "id = ?", "a").Error)
	require.Equal(t, snapshot, string(stored.Metadata))
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", "b").UpdateColumn("metadata", types.JSON(`{"keep":"yes"}`)).Error)
	before := string(stored.Metadata)
	require.NoError(t, search.PrepareSourceCoverage(newSharedAccessContext(), rows))
	require.NoError(t, db.First(&stored, "id = ?", "a").Error)
	require.Equal(t, before, string(stored.Metadata), "idempotent")
	require.Error(t, search.PrepareSourceCoverage(newSharedAccessContext(), []*types.SearchResult{{ID: "bad", KnowledgeID: "a", KnowledgeBaseID: "other"}}))
}
