package service

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Tencent/WeKnora/internal/application/repository"
	rs "github.com/Tencent/WeKnora/internal/application/repository/retriever/sqlite"
	"github.com/Tencent/WeKnora/internal/types"
	sv "github.com/asg017/sqlite-vec-go-bindings/cgo"
	"github.com/stretchr/testify/require"
	gs "gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"
)

func TestIndependentFullRetrievalFixture(t *testing.T) {
	root := os.Getenv("WEKNORA_NEW_FLOW_ROOT")
	if root == "" {
		t.Skip("explicit independent fixture only")
	}
	out := filepath.Join(root, "outputs/final-three")
	var rows []struct {
		ID, Doc, File, Type, Content, EmbeddingContent string
		Start, End                                     int
		Vector                                         []float32 `json:"vector"`
	}
	b, e := os.ReadFile(filepath.Join(out, "new-vectors.json"))
	require.NoError(t, e)
	require.NoError(t, json.Unmarshal(b, &rows))
	var queries []struct {
		ID, Question string
		Vector       []float32
	}
	b, e = os.ReadFile(filepath.Join(out, "new-queries.json"))
	require.NoError(t, e)
	require.NoError(t, json.Unmarshal(b, &queries))
	load := os.Getenv("WEKNORA_NEW_FLOW_LOAD") == "true"
	if load {
		original := rows
		rows = nil
		for i := 0; i < 120; i++ {
			for _, r := range original {
				r.ID = fmt.Sprintf("load-%03d-%s", i, r.ID)
				r.Doc = fmt.Sprintf("load-%03d-%s", i, r.Doc)
				rows = append(rows, r)
			}
		}
	}
	path := filepath.Join(out, "new-merge.db")
	if load {
		path = filepath.Join(out, "large-retrieval.db")
	}
	_, e = os.Stat(path)
	require.True(t, os.IsNotExist(e), "do not overwrite independent index")
	sv.Auto()
	db, e := gorm.Open(gs.Open(path), &gorm.Config{})
	require.NoError(t, e)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Chunk{}))
	svc := &knowledgeBaseService{kgRepo: repository.NewKnowledgeRepository(db), chunkRepo: repository.NewChunkRepository(db)}
	repo := rs.NewSQLiteRetrieveEngineRepository(db)
	docs := map[string]bool{}
	indices := map[string]int{}
	infos := []*types.IndexInfo{}
	vectors := map[string][]float32{}
	for _, r := range rows {
		if !docs[r.Doc] {
			require.NoError(t, db.Create(&types.Knowledge{ID: r.Doc, TenantID: 1, KnowledgeBaseID: "kb", Title: r.File, FileName: r.File, Type: "file", EnableStatus: "enabled", ParseStatus: types.ParseStatusCompleted}).Error)
			docs[r.Doc] = true
		}
		require.NoError(t, db.Create(&types.Chunk{ID: r.ID, TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: r.Doc, Content: r.Content, SourceContent: r.Content, StartAt: r.Start, EndAt: r.End, ChunkIndex: indices[r.Doc], ChunkType: types.ChunkTypeText, IsEnabled: true, IndexStatus: "ready"}).Error)
		indices[r.Doc]++
		infos = append(infos, &types.IndexInfo{SourceID: r.ID, SourceType: types.ChunkSourceType, ChunkID: r.ID, KnowledgeID: r.Doc, KnowledgeBaseID: "kb", Content: r.EmbeddingContent, IsEnabled: true})
		vectors[r.ID] = r.Vector
	}
	require.NoError(t, repo.BatchSave(context.Background(), infos, map[string]any{"embedding": vectors}))
	cases := []any{}
	channels := []any{}
	if load {
		for _, n := range []int{1, 4, 8} {
			var wg sync.WaitGroup
			var mu sync.Mutex
			dur := []float64{}
			fail := 0
			for i := 0; i < n; i++ {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					for j := 0; j < 6; j++ {
						q := queries[(worker+j)%len(queries)]
						start := time.Now()
						ctx := newSharedAccessContext()
						hits, err := repo.Retrieve(ctx, types.RetrieveParams{Query: q.Question, Embedding: q.Vector, KnowledgeBaseIDs: []string{"kb"}, TopK: 150, Threshold: .2})
						if err == nil {
							v, k := classifyRetrievalResults(ctx, hits)
							fused := fuseOrDeduplicate(ctx, v, k, nil)
							if len(fused) > 30 {
								fused = fused[:30]
							}
							var result []*types.SearchResult
							result, err = svc.processSearchResults(ctx, fused, 30, true)
							if err == nil && len(result) != 30 {
								err = fmt.Errorf("candidate count %d", len(result))
							}
						}
						mu.Lock()
						dur = append(dur, float64(time.Since(start).Microseconds())/1000)
						if err != nil {
							fail++
						}
						mu.Unlock()
					}
				}(i)
			}
			wg.Wait()
			sort.Float64s(dur)
			t.Logf("synthetic_documents=%d chunks=%d concurrency=%d requests=%d errors=%d p50_ms=%.3f p95_ms=%.3f max_ms=%.3f", len(docs), len(rows), n, len(dur), fail, dur[len(dur)/2], dur[(len(dur)-1)*95/100], dur[len(dur)-1])
			require.Zero(t, fail)
		}
		return
	}
	for _, q := range queries {
		ctx := newSharedAccessContext()
		hits, e := repo.Retrieve(ctx, types.RetrieveParams{Query: q.Question, Embedding: q.Vector, KnowledgeBaseIDs: []string{"kb"}, TopK: 150, Threshold: .2})
		require.NoError(t, e)
		v, k := classifyRetrievalResults(ctx, hits)
		fused := fuseOrDeduplicate(ctx, v, k, nil)
		if len(fused) > 30 {
			fused = fused[:30]
		}
		result, e := svc.processSearchResults(ctx, fused, 30, true)
		require.NoError(t, e)
		require.NoError(t, svc.PrepareSourceCoverage(ctx, result))
		require.Len(t, result, 30, "fixed candidate budget; do not pad missing hits")
		cases = append(cases, map[string]any{"suite": "independent", "id": q.ID, "query": q.Question, "candidates": result})
		channels = append(channels, map[string]any{"id": q.ID, "channels": hits})
	}
	b, e = json.MarshalIndent(cases, "", "  ")
	require.NoError(t, e)
	require.NoError(t, os.WriteFile(filepath.Join(out, "new-candidates.json"), b, 0600))
	b, e = json.MarshalIndent(channels, "", "  ")
	require.NoError(t, e)
	require.NoError(t, os.WriteFile(filepath.Join(out, "new-channels.json"), b, 0600))
}
