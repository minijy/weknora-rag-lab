package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	repo "github.com/Tencent/WeKnora/internal/application/repository/retriever/sqlite"
	"github.com/Tencent/WeKnora/internal/models/embedding"
	"github.com/Tencent/WeKnora/internal/models/rerank"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
	sqlitevec "github.com/asg017/sqlite-vec-go-bindings/cgo"
	gs "gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"math"
	"os"
	"sort"
)

type row struct {
	ID, Doc, File, Type, Content, EmbeddingContent string
	Start, End                                     int
	Vector                                         []float32 `json:"vector,omitempty"`
}

func main() {
	if os.Args[1] == "migrate" {
		migrateRetrieve()
		return
	}
	if os.Args[1] == "seed" || os.Args[1] == "append" {
		seed()
		return
	}
	if os.Args[1] == "rerank" {
		rank()
		return
	}
	retrieve()
}
func rank() {
	var models []types.Model
	read(os.Args[2], &models)
	client, e := rerank.NewReranker(rerank.ConfigFromModel(&models[1], "", ""))
	must(e)
	var cases []struct {
		Suite, ID, Query string
		Pool             []struct {
			ID, Passage string
			Source      row
		}
	}
	read(os.Args[3], &cases)
	var output []any
	for _, c := range cases {
		if len(c.Pool) != 30 {
			panic("changed candidate cap")
		}
		docs := []string{}
		ids := []string{}
		differences := []string{}
		for _, p := range c.Pool {
			docs = append(docs, p.Passage)
			ids = append(ids, p.ID)
			view := reranking.ModelPassage(context.Background(), &types.SearchResult{ID: p.ID, Content: p.Source.Content, ChunkType: p.Source.Type})
			if view != p.Passage {
				differences = append(differences, p.ID)
			}
		}
		scores, e := client.Rerank(context.Background(), c.Query, docs)
		must(e)
		if len(scores) != 30 {
			panic("rerank dropped candidates")
		}
		byindex := make([]float64, 30)
		seen := map[int]bool{}
		for _, s := range scores {
			if s.Index < 0 || s.Index >= 30 || seen[s.Index] {
				panic("invalid score index")
			}
			seen[s.Index] = true
			byindex[s.Index] = s.RelevanceScore
		}
		order := make([]int, 30)
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(i, j int) bool {
			a, b := order[i], order[j]
			if byindex[a] != byindex[b] {
				return byindex[a] > byindex[b]
			}
			return ids[a] < ids[b]
		})
		ranked := []string{}
		for _, i := range order {
			ranked = append(ranked, ids[i])
		}
		output = append(output, map[string]any{"suite": c.Suite, "id": c.ID, "query": c.Query, "baseline_ids": ids, "model_order_ids": ranked, "scores": byindex, "ordinary_passage_changed_ids": differences})
	}
	write(os.Args[4], output)
	fmt.Println("Replayed", len(cases), "fixed 30-candidate batches through production reranker client")
}
func retrieve() {
	kbID := os.Getenv("WEKNORA_REPLAY_KB_ID")
	if kbID == "" {
		kbID = "frozen-integration"
	}
	var models []types.Model
	read(os.Args[2], &models)
	client, e := embedding.NewEmbedder(embedding.ConfigFromModel(&models[0], "", ""), nil, nil)
	must(e)
	var rows []row
	read(os.Args[3], &rows)
	var queries []struct {
		ID, Question string
		Vector       []float32
	}
	read(os.Args[4], &queries)
	encode := func(texts []string, expected [][]float32, query bool) [][]float32 {
		ctx := context.Background()
		if query {
			ctx = types.WithEmbedQuery(ctx)
		}
		vectors, e := client.BatchEmbed(ctx, texts)
		must(e)
		if len(vectors) != len(expected) {
			panic("changed vector count")
		}
		for i, v := range vectors {
			if len(v) != 1024 || len(v) != len(expected[i]) {
				panic("wrong dimension")
			}
			for j, x := range v {
				if math.Abs(float64(x-expected[i][j])) > 1e-7 {
					panic("changed cached vector")
				}
			}
		}
		return vectors
	}
	for start := 0; start < len(rows); start += 100 {
		end := min(start+100, len(rows))
		var texts []string
		var expected [][]float32
		for _, r := range rows[start:end] {
			texts = append(texts, r.EmbeddingContent)
			expected = append(expected, r.Vector)
		}
		vectors := encode(texts, expected, false)
		for i, v := range vectors {
			rows[start+i].Vector = v
		}
	}
	var texts []string
	var expected [][]float32
	for _, q := range queries {
		texts = append(texts, q.Question)
		expected = append(expected, q.Vector)
	}
	vectors := encode(texts, expected, true)
	for i, v := range vectors {
		queries[i].Vector = v
	}
	if _, e := os.Stat(os.Args[5]); e == nil {
		panic("refuse overwrite index")
	}
	sqlitevec.Auto()
	db, e := gorm.Open(gs.Open(os.Args[5]), &gorm.Config{})
	must(e)
	must(db.Exec("CREATE TABLE chunks(id TEXT, chunk_type TEXT, is_enabled BOOLEAN)").Error)
	repository := repo.NewSQLiteRetrieveEngineRepository(db)
	infos := make([]*types.IndexInfo, 0, len(rows))
	embeddings := map[string][]float32{}
	for _, r := range rows {
		infos = append(infos, &types.IndexInfo{SourceID: r.ID, SourceType: types.ChunkSourceType, ChunkID: r.ID, KnowledgeID: r.Doc, KnowledgeBaseID: kbID, Content: r.EmbeddingContent, IsEnabled: true})
		embeddings[r.ID] = r.Vector
	}
	must(repository.BatchSave(context.Background(), infos, map[string]any{"embedding": embeddings}))
	results := []any{}
	for _, q := range queries {
		channels, e := repository.Retrieve(context.Background(), types.RetrieveParams{Query: q.Question, Embedding: q.Vector, KnowledgeBaseIDs: []string{kbID}, TopK: 150, Threshold: 0.2})
		must(e)
		results = append(results, map[string]any{"id": q.ID, "question": q.Question, "channels": channels})
	}
	write(os.Args[6], results)
	fmt.Println("Indexed", len(rows), "1024-d rows, replayed", len(queries), "queries via production embedding client and SQLite repository")
}
func read(p string, v any) { b, e := os.ReadFile(p); must(e); must(json.Unmarshal(b, v)) }
func write(p string, v any) {
	b, e := json.MarshalIndent(v, "", "  ")
	must(e)
	must(os.WriteFile(p, b, 0600))
}
func must(e error) {
	if e != nil {
		panic(e)
	}
}

// seed copies frozen chunks and already verified vectors into an isolated app DB.
func seed() {
	var rows []row
	read(os.Args[2], &rows)
	var params struct {
		KBID, EmbeddingModelID string
		TenantID               uint64
	}
	read(os.Args[4], &params)
	sqlitevec.Auto()
	db, e := gorm.Open(gs.Open(os.Args[3]), &gorm.Config{})
	must(e)
	var count int64
	must(db.Raw("SELECT count(*) FROM chunks WHERE knowledge_base_id=?", params.KBID).Scan(&count).Error)
	if count != 0 && os.Args[1] != "append" {
		panic("refuse overwrite populated validation KB")
	}
	docs := map[string]bool{}
	indices := map[string]int{}
	for _, r := range rows {
		if !docs[r.Doc] {
			must(db.Exec("INSERT INTO knowledges(id,tenant_id,knowledge_base_id,type,title,source,parse_status,enable_status,embedding_model_id,file_name,summary_status) VALUES(?,?,?,?,?,?,?,?,?,?,?)", r.Doc, params.TenantID, params.KBID, "file", r.File, "frozen-local-replay", "completed", "enabled", params.EmbeddingModelID, r.File, "none").Error)
			docs[r.Doc] = true
		}
		must(db.Exec("INSERT INTO chunks(id,tenant_id,knowledge_base_id,knowledge_id,content,source_content,chunk_index,start_at,end_at,chunk_type,is_enabled) VALUES(?,?,?,?,?,?,?,?,?,?,?)", r.ID, params.TenantID, params.KBID, r.Doc, r.Content, r.Content, indices[r.Doc], r.Start, r.End, r.Type, true).Error)
		indices[r.Doc]++
	}
	repository := repo.NewSQLiteRetrieveEngineRepository(db)
	infos := []*types.IndexInfo{}
	vectors := map[string][]float32{}
	for _, r := range rows {
		infos = append(infos, &types.IndexInfo{SourceID: r.ID, SourceType: types.ChunkSourceType, ChunkID: r.ID, KnowledgeID: r.Doc, KnowledgeBaseID: params.KBID, Content: r.EmbeddingContent, IsEnabled: true})
		vectors[r.ID] = r.Vector
	}
	must(repository.BatchSave(context.Background(), infos, map[string]any{"embedding": vectors}))
	fmt.Println("Seeded", len(rows), "frozen rows and", len(docs), "documents into isolated validation KB; no parsing or inference")
}

func migrateRetrieve() {
	sqlitevec.Auto()
	db, e := gorm.Open(gs.Open(os.Args[2]), &gorm.Config{})
	must(e)
	digest := func(sql string) string {
		var rows []map[string]any
		must(db.Raw(sql).Scan(&rows).Error)
		raw, e := json.Marshal(rows)
		must(e)
		return fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	beforeBody := digest("SELECT id,source_id,knowledge_id,knowledge_base_id,content,dimension,is_enabled FROM lite_embeddings ORDER BY id")
	beforeVec := digest("SELECT rowid,hex(embedding) AS bytes FROM vec_embeddings_1024 ORDER BY rowid")
	repository := repo.NewSQLiteRetrieveEngineRepository(db)
	afterBody := digest("SELECT id,source_id,knowledge_id,knowledge_base_id,content,dimension,is_enabled FROM lite_embeddings ORDER BY id")
	afterVec := digest("SELECT rowid,hex(embedding) AS bytes FROM vec_embeddings_1024 ORDER BY rowid")
	if beforeBody != afterBody || beforeVec != afterVec {
		panic("FTS migration modified source rows or vectors")
	}
	var queries []struct {
		ID, Question string
		Vector       []float32
	}
	read(os.Args[3], &queries)
	kb := os.Getenv("WEKNORA_REPLAY_KB_ID")
	if kb == "" {
		kb = "frozen-integration"
	}
	output := []any{}
	for _, q := range queries {
		channels, e := repository.Retrieve(context.Background(), types.RetrieveParams{Query: q.Question, Embedding: q.Vector, KnowledgeBaseIDs: []string{kb}, TopK: 150, Threshold: 0.2})
		must(e)
		output = append(output, map[string]any{"id": q.ID, "question": q.Question, "channels": channels})
	}
	write(os.Args[4], output)
	var schema string
	must(db.Raw("SELECT sql FROM sqlite_master WHERE name='lite_embeddings_fts'").Scan(&schema).Error)
	write(os.Args[4]+".migration.json", map[string]any{"source_rows_unchanged": true, "vectors_unchanged": true, "source_rows_sha256": afterBody, "vectors_sha256": afterVec, "fts_schema": schema, "questions": len(queries)})
	fmt.Println("Migrated FTS only and replayed", len(queries), "saved query vectors")
}
