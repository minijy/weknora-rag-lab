package sqlite

import (
	"context"
	"fmt"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestBatchSaveExceedsSingleStatementBindLimit(t *testing.T) {
	r := newSQLiteRetrieverTestRepository(t)
	infos := []*types.IndexInfo{}
	vectors := map[string][]float32{}
	for i := 0; i < 4000; i++ {
		row := sqliteTestIndex(fmt.Sprintf("bulk-%04d", i), "kb", "doc", "", true)
		row.Content = "ordinary source body"
		infos = append(infos, row)
		vectors[row.SourceID] = []float32{1, 0}
	}
	require.NoError(t, r.BatchSave(context.Background(), infos, map[string]any{"embedding": vectors}))
	var count int64
	require.NoError(t, r.db.Table("lite_embeddings").Count(&count).Error)
	require.EqualValues(t, 4000, count)
}
