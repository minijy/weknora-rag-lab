package sqlite

import (
	"context"
	"errors"
	"fmt"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	"strings"
	"testing"
)

func TestFTSMetadataDoesNotAffectScoresOrFilters(t *testing.T) {
	var baseline []float64
	for _, metadata := range []string{"tiny", "very long machine identifier with many separate irrelevant tokens 123 456 789"} {
		t.Run(metadata, func(t *testing.T) {
			repository := newSQLiteRetrieverTestRepository(t)
			if repository.ftsUnavailable {
				t.Skip("requires sqlite_fts5")
			}
			for i, body := range []string{"alpha alpha brief", "alpha with more ordinary source words", "alpha foreign material"} {
				kb := metadata
				if i == 2 {
					kb = "other-workspace"
				}
				row := sqliteTestIndex(fmt.Sprintf("%s-%d", metadata, i), kb, metadata+" document", "", true)
				row.Content = body
				saveSQLiteTestVector(t, repository, row, []float32{1, 0})
			}
			result, err := repository.keywordsRetrieve(context.Background(), types.RetrieveParams{Query: "alpha", TopK: 10, KnowledgeBaseIDs: []string{metadata}})
			require.NoError(t, err)
			require.Len(t, result, 1)
			require.Len(t, result[0].Results, 2)
			scores := []float64{}
			for _, row := range result[0].Results {
				require.Equal(t, metadata, row.KnowledgeBaseID)
				scores = append(scores, row.Score)
			}
			if baseline == nil {
				baseline = scores
			} else {
				require.Equal(t, baseline, scores, "metadata must not contribute to BM25 length/statistics")
			}
			require.Empty(t, keywordSearch(t, repository, "machine"), "metadata-only terms cannot become evidence")
		})
	}
}

func TestFTSLegacyMetadataMigrationIsAtomicAndIdempotent(t *testing.T) {
	for _, content := range []string{"''", "'lite_embeddings'"} {
		t.Run(content, func(t *testing.T) {
			repository := newSQLiteRetrieverTestRepository(t)
			if repository.ftsUnavailable {
				t.Skip("requires sqlite_fts5")
			}
			row := sqliteTestIndex("legacy-id", "workspace", "doc", "", true)
			row.Content = "alpha 原始正文"
			saveSQLiteTestVector(t, repository, row, []float32{1, 0})
			require.NoError(t, repository.db.Exec("DROP TABLE lite_embeddings_fts").Error)
			legacy := fmt.Sprintf("CREATE VIRTUAL TABLE lite_embeddings_fts USING fts5(content,source_id,chunk_id,knowledge_id,knowledge_base_id,content=%s,contentless_delete=1,tokenize='unicode61')", content)
			if content != "''" {
				legacy = strings.ReplaceAll(legacy, ",contentless_delete=1", "")
			}
			require.NoError(t, repository.db.Exec(legacy).Error)
			var indexed sqliteEmbedding
			require.NoError(t, repository.db.Where("source_id = ?", row.SourceID).First(&indexed).Error)
			require.NoError(t, repository.db.Exec(fts5InsertSQL, indexed.ID, tokenizeCJKBigram(indexed.Content), indexed.SourceID, indexed.ChunkID, indexed.KnowledgeID, indexed.KnowledgeBaseID).Error)
			require.Len(t, keywordSearch(t, repository, "alpha"), 1)

			var beforeSQL string
			require.NoError(t, repository.db.Raw("SELECT sql FROM sqlite_master WHERE name='lite_embeddings_fts'").Scan(&beforeSQL).Error)
			name := "test:reject_fts_population"
			reject := func(tx *gorm.DB) {
				if strings.HasPrefix(strings.ToLower(strings.TrimSpace(tx.Statement.SQL.String())), "insert into lite_embeddings_fts") {
					tx.AddError(errors.New("injected migration population failure"))
				}
			}
			require.NoError(t, repository.db.Callback().Raw().Before("gorm:raw").Register(name, reject))
			err := repository.initFTS5()
			require.Error(t, err)
			failed := NewSQLiteRetrieveEngineRepository(repository.db).(*sqliteRepository)
			require.Error(t, failed.ftsInitErr)
			_, err = failed.keywordsRetrieve(context.Background(), types.RetrieveParams{Query: "alpha", TopK: 10})
			require.Error(t, err, "failed migration must not serve legacy keyword scores")
			victim := sqliteTestIndex("new-row", "workspace", "doc", "", true)
			err = failed.Save(context.Background(), victim, map[string]any{"embedding": map[string][]float32{victim.SourceID: {0, 1}}})
			require.Error(t, err, "failed migration must not commit new index data")
			require.EqualValues(t, 1, countSQLiteRows(t, repository, "SELECT count(*) FROM lite_embeddings"))

			require.NoError(t, repository.db.Callback().Raw().Remove(name))
			var afterSQL string
			require.NoError(t, repository.db.Raw("SELECT sql FROM sqlite_master WHERE name='lite_embeddings_fts'").Scan(&afterSQL).Error)
			require.Equal(t, beforeSQL, afterSQL, "failed rebuild must roll back old schema")
			require.Len(t, keywordSearch(t, repository, "alpha"), 1, "failed rebuild must restore the old searchable rows")

			require.NoError(t, repository.initFTS5())
			require.NoError(t, repository.db.Raw("SELECT sql FROM sqlite_master WHERE name='lite_embeddings_fts'").Scan(&afterSQL).Error)
			require.True(t, ftsMetadataUnindexed(afterSQL))
			require.Len(t, keywordSearch(t, repository, "alpha"), 1)
			require.EqualValues(t, 1, countSQLiteRows(t, repository, "SELECT count(*) FROM vec_embeddings_2"))
			require.EqualValues(t, 1, countSQLiteRows(t, repository, "SELECT count(*) FROM lite_embeddings"))
			require.NoError(t, repository.db.Callback().Raw().Before("gorm:raw").Register(name, reject))
			require.NoError(t, repository.initFTS5(), "current schema must not rebuild")
			require.NoError(t, repository.db.Callback().Raw().Remove(name))
		})
	}
}
