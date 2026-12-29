package service

import (
	"fmt"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	gs "gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"
)

func TestSourceCatalogLargeConcurrentRequests(t *testing.T) {
	db, err := gorm.Open(gs.Open(filepath.Join(t.TempDir(), "catalog.db")+"?_journal_mode=WAL&_busy_timeout=5000"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	search := &knowledgeBaseService{kgRepo: repository.NewKnowledgeRepository(db)}
	for i := 0; i < 240; i++ {
		seedKnowledge(t, db, &types.Knowledge{ID: fmt.Sprintf("doc-%03d", i), TenantID: 1, KnowledgeBaseID: "kb", Type: "file", Title: fmt.Sprintf("Document %03d", i), FileName: fmt.Sprintf("document-%03d.md", i), ParseStatus: types.ParseStatusCompleted})
	}
	// Freeze warm baseline separately; concurrent refresh must preserve versions.
	makeRows := func() []*types.SearchResult {
		out := []*types.SearchResult{}
		for i := 0; i < 30; i++ {
			out = append(out, &types.SearchResult{ID: fmt.Sprint(i), KnowledgeID: fmt.Sprintf("doc-%03d", i), KnowledgeBaseID: "kb", Content: "original evidence", Score: .42})
		}
		return out
	}
	require.NoError(t, search.PrepareSourceCoverage(newSharedAccessContext(), makeRows()))
	for _, n := range []int{1, 4, 8} {
		var wg sync.WaitGroup
		var mu sync.Mutex
		dur := []float64{}
		fail := 0
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := 0; j < 8; j++ {
					start := time.Now()
					rows := makeRows()
					err := search.PrepareSourceCoverage(newSharedAccessContext(), rows)
					mu.Lock()
					dur = append(dur, float64(time.Since(start).Microseconds())/1000)
					if err != nil {
						fail++
					}
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		sort.Float64s(dur)
		t.Logf("documents=240 candidates=30 concurrency=%d requests=%d errors=%d p50_ms=%.3f p95_ms=%.3f max_ms=%.3f", n, len(dur), fail, dur[len(dur)/2], dur[(len(dur)-1)*95/100], dur[len(dur)-1])
		require.Zero(t, fail)
	}
}
