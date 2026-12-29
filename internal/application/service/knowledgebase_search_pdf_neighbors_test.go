package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestPublicPDFNeighborsPreserveSourceAndPrimaryResults(t *testing.T) {
	svc, db := newKnowledgeSharedAccessService(t, nil)
	require.NoError(t, db.AutoMigrate(&types.Chunk{}))
	search := &knowledgeBaseService{kgRepo: svc.repo, chunkRepo: repository.NewChunkRepository(db)}
	doc := &types.Knowledge{
		ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", Type: "file", FileType: "pdf",
		ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled", FileHash: "published-source",
		Metadata: types.JSON(`{"grounding_scope":"public_reference"}`),
	}
	seedKnowledge(t, db, doc)
	pool := []*types.IndexWithScore{
		{ChunkID: "anchor", KnowledgeID: doc.ID, Score: 0.8},
		{ChunkID: "later", KnowledgeID: doc.ID, Score: 0.7},
		{ChunkID: "last", KnowledgeID: doc.ID, Score: 0.6},
		{ChunkID: "tagged", KnowledgeID: doc.ID, Score: 0.5},
	}
	for _, chunk := range []*types.Chunk{
		{ID: "anchor", ChunkIndex: 1, PreChunkID: "other", NextChunkID: "continuation"},
		{ID: "continuation", ChunkIndex: 2},
		{ID: "other", KnowledgeID: "other-document", ChunkIndex: 0},
		{ID: "later", ChunkIndex: 3, PreChunkID: "continuation", NextChunkID: "unsynced"},
		{ID: "unsynced", ChunkIndex: 4, IndexStatus: "failed"},
		{ID: "last", ChunkIndex: 6, PreChunkID: "prior-source"},
		{ID: "prior-source", ChunkIndex: 5, SourceLocators: types.SourceLocators{
			{Type: types.SourceLocatorPDF, SourceHash: "old-source", Page: 5},
		}},
		{ID: "tagged", ChunkIndex: 8, TagID: "search-scope", NextChunkID: "different-tag"},
		{ID: "different-tag", ChunkIndex: 9, TagID: "other-scope"},
	} {
		chunk.TenantID, chunk.KnowledgeBaseID = 1, "kb"
		if chunk.KnowledgeID == "" {
			chunk.KnowledgeID = doc.ID
		}
		chunk.ChunkType, chunk.Content, chunk.IsEnabled = types.ChunkTypeText, chunk.ID, true
		if len(chunk.SourceLocators) == 0 {
			chunk.SourceLocators = types.SourceLocators{
				{Type: types.SourceLocatorPDF, SourceHash: "published-source", Page: chunk.ChunkIndex + 1},
			}
		}
		require.NoError(t, db.Create(chunk).Error)
	}

	ctx := newSharedAccessContext()
	defaultRows, err := search.processSearchResults(ctx, pool, len(pool), true)
	require.NoError(t, err)
	require.Len(t, defaultRows, 4)
	rows, err := search.processSearchResultsAtRevisions(ctx, pool, len(pool), true, nil, true)
	require.NoError(t, err)
	require.Len(t, rows, 5)
	require.Equal(t, defaultRows, rows[:4])
	neighbor := rows[4]
	require.Equal(t, "continuation", neighbor.ID)
	require.Equal(t, 0.0, neighbor.Score)
	require.False(t, neighbor.HybridTopConsensus)
	require.Equal(t, types.MatchTypeNearByChunk, neighbor.MatchType)
	require.Equal(t, doc.ID, neighbor.KnowledgeID)
	require.Len(t, neighbor.SourceLocators, 1)
	require.Equal(t, 3, neighbor.SourceLocators[0].Page)
	require.Equal(t, "published-source", neighbor.SourceLocators[0].SourceHash)

	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", doc.ID).
		Update("metadata", types.JSON(`{"grounding_scope":"case_record"}`)).Error)
	rows, err = search.processSearchResultsAtRevisions(ctx, pool, len(pool), true, nil, true)
	require.NoError(t, err)
	require.Len(t, rows, 4)
}
