package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSourceDescriptorSurvivesPersistenceAndSearchHydration(t *testing.T) {
	svc, db := newKnowledgeSharedAccessService(t, nil)
	require.NoError(t, db.AutoMigrate(&types.Chunk{}))
	search := &knowledgeBaseService{kgRepo: svc.repo, chunkRepo: repository.NewChunkRepository(db)}
	for _, kb := range []string{"first-kb", "second-kb"} {
		knowledge := &types.Knowledge{ID: "doc-" + kb, TenantID: 1, KnowledgeBaseID: kb,
			Type: "file", Title: "Neutral title", ParseStatus: types.ParseStatusCompleted,
			Metadata:       types.JSON(`{"parser":{"version":2},"existing":"retained"}`),
			CustomMetadata: types.JSON(`{"note":"user text"}`)}
		require.NoError(t, reranking.SetSourceDescriptor(knowledge, reranking.SourceDescriptor{
			CatalogID: "catalog-v1", Aliases: []string{"Widget Act"},
		}))
		seedKnowledge(t, db, knowledge)
		chunk := &types.Chunk{ID: "chunk-" + kb, TenantID: 1, KnowledgeBaseID: kb,
			KnowledgeID: knowledge.ID, Content: "Original evidence remains unchanged.",
			ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready"}
		require.NoError(t, db.Create(chunk).Error)
		rows, err := search.processSearchResults(newSharedAccessContext(), []*types.IndexWithScore{
			{ChunkID: chunk.ID, KnowledgeID: knowledge.ID, Score: .7},
		}, 1, false)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, chunk.Content, rows[0].Content)
		require.Equal(t, .7, rows[0].Score)
		require.Equal(t, "retained", rows[0].Metadata["existing"])
		require.Contains(t, rows[0].KnowledgeCustomMetadata, "user text")
		require.NotContains(t, rows[0].KnowledgeCustomMetadata, "catalog-v1")
		matches := reranking.ResolveNamedSources("What does Widget Act require?", rows)
		require.Len(t, matches, 1)
		require.Equal(t, knowledge.ID, matches[0].KnowledgeID)
	}
}
