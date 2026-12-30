package service

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type reviewServiceKnowledgeRepo struct {
	interfaces.KnowledgeRepository
	knowledge *types.Knowledge
	queue     []*types.Knowledge
}

func TestReviewExcerptsUseUnicodeOffsets(t *testing.T) {
	blocks := []types.ParseBlock{
		{Start: 1, End: 4},
		{Start: 1, End: 3, Text: "already stored"},
		{Start: 2, End: 99},
	}
	populateReviewExcerpts(blocks, []rune("表格内容"))
	require.Equal(t, "格内容", blocks[0].Text)
	require.Equal(t, "already stored", blocks[1].Text)
	require.Empty(t, blocks[2].Text)
}

func (r *reviewServiceKnowledgeRepo) GetKnowledgeByID(_ context.Context, _ uint64, id string) (*types.Knowledge, error) {
	if r.knowledge != nil && r.knowledge.ID == id {
		return r.knowledge, nil
	}
	return nil, nil
}

func (r *reviewServiceKnowledgeRepo) UpdateKnowledge(_ context.Context, k *types.Knowledge) error {
	r.knowledge = k
	return nil
}

func (r *reviewServiceKnowledgeRepo) UpdateKnowledgeColumn(_ context.Context, _ string, _ string, _ interface{}) error {
	return nil
}

func (r *reviewServiceKnowledgeRepo) ListKnowledgeReviewQueue(_ context.Context, _ uint64, _ string, _, _ int) ([]*types.Knowledge, error) {
	return r.queue, nil
}

type reviewArtifactFileSvc struct {
	interfaces.FileService
	files map[string]string
}

func (f *reviewArtifactFileSvc) SaveBytes(_ context.Context, data []byte, _ uint64, name string, _ bool) (string, error) {
	if f.files == nil {
		f.files = make(map[string]string)
	}
	path := "local://artifacts/" + name
	f.files[path] = string(data)
	return path, nil
}

func (f *reviewArtifactFileSvc) GetFile(_ context.Context, filePath string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(f.files[filePath])), nil
}

func (f *reviewArtifactFileSvc) DeleteFile(_ context.Context, filePath string) error {
	delete(f.files, filePath)
	return nil
}

type reviewChunkRepo struct {
	interfaces.ChunkRepository
	chunks []*types.Chunk
}

func (r *reviewChunkRepo) ListChunksByKnowledgeIDAndTypes(
	_ context.Context, _ uint64, _ string, chunkTypes []types.ChunkType,
) ([]*types.Chunk, error) {
	allowed := make(map[types.ChunkType]struct{}, len(chunkTypes))
	for _, ct := range chunkTypes {
		allowed[ct] = struct{}{}
	}
	var out []*types.Chunk
	for _, ch := range r.chunks {
		if _, ok := allowed[ch.ChunkType]; ok {
			out = append(out, ch)
		}
	}
	return out, nil
}

func (r *reviewChunkRepo) ListChunksByID(_ context.Context, _ uint64, ids []string) ([]*types.Chunk, error) {
	want := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		want[id] = struct{}{}
	}
	var out []*types.Chunk
	for _, ch := range r.chunks {
		if _, ok := want[ch.ID]; ok {
			out = append(out, ch)
		}
	}
	return out, nil
}

func TestPersistDocumentParseArtifactsRespectsReviewPolicy(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	svc := &knowledgeService{
		repo: &reviewServiceKnowledgeRepo{},
	}

	t.Run("clean document auto-publishes under on_anomaly", func(t *testing.T) {
		fileSvc := &reviewArtifactFileSvc{}
		knowledge := &types.Knowledge{ID: "k-clean", TenantID: 1, FileHash: "h1"}
		svc.repo.(*reviewServiceKnowledgeRepo).knowledge = knowledge

		res := &types.ReadResult{
			MarkdownContent: "clean text",
			ParseManifest: &types.DocumentParseManifest{
				SchemaVersion: "1.0",
				Blocks: []types.ParseBlock{{
					ID: "b1", Kind: "text", Start: 0, End: 10, Status: types.BlockStatusCompleted, Route: "text",
				}},
			},
		}
		res.ParseManifest.RebuildReport()

		require.NoError(t, svc.persistDocumentParseArtifacts(
			ctx, fileSvc, knowledge, res, "clean text", types.DocumentReviewPolicyOnAnomaly, false,
		))
		require.Equal(t, types.ParseBlockOffsetArtifact, res.ParseManifest.OffsetArtifact)
		require.False(t, knowledge.IsDocumentReviewPending())
		state, err := knowledge.DocumentReviewState()
		require.NoError(t, err)
		require.Nil(t, state)
	})

	t.Run("manual_review manifest is held under on_anomaly", func(t *testing.T) {
		fileSvc := &reviewArtifactFileSvc{}
		knowledge := &types.Knowledge{ID: "k-enc", TenantID: 1, FileHash: "h2"}
		svc.repo.(*reviewServiceKnowledgeRepo).knowledge = knowledge

		res := &types.ReadResult{
			MarkdownContent: "",
			ParseManifest: &types.DocumentParseManifest{
				SchemaVersion: "1.0",
				Blocks: []types.ParseBlock{{
					ID: "pdf-encrypted", Kind: "document", Start: 0, End: 0,
					Status: types.BlockStatusManualReview, Route: "pdf.decrypt",
					Issues: []types.ParseIssue{{Code: "encrypted_pdf", Message: "password required"}},
				}},
			},
		}
		res.ParseManifest.RebuildReport()

		require.NoError(t, svc.persistDocumentParseArtifacts(
			ctx, fileSvc, knowledge, res, "", types.DocumentReviewPolicyOnAnomaly, false,
		))
		require.True(t, knowledge.IsDocumentReviewPending())
		state, err := knowledge.DocumentReviewState()
		require.NoError(t, err)
		require.NotNil(t, state)
		require.Equal(t, types.DocumentReviewPending, state.Status)
	})
}

func TestReconcileMultimodalParseReportHoldsUnresolvedDocumentForReview(t *testing.T) {
	ctx := context.Background()
	knowledge := &types.Knowledge{ID: "k-scan", TenantID: 1, EnableStatus: "enabled"}
	require.NoError(t, knowledge.SetParseArtifactState(&types.KnowledgeParseArtifactState{
		SchemaVersion: "1.0",
		Attempt:       1,
		Artifacts:     []types.ParseArtifactRef{{Kind: "parse_manifest", Path: "local://m.json", SHA256: "abc123"}},
		Report: types.ParseQualityReport{
			Status: "partial", BlockCount: 2, CompletedBlocks: 0, UnresolvedBlocks: 2,
			CountsByKind:   map[string]int{"image": 2},
			CountsByStatus: map[string]int{types.BlockStatusPending: 2},
			Issues:         []types.ParseIssue{{Code: "multimodal_required", BlockID: "image-1"}},
		},
	}))
	repo := &reviewServiceKnowledgeRepo{knowledge: knowledge}
	pp := &KnowledgePostProcessService{knowledgeRepo: repo}

	// Only 1 of 2 images produced an OCR chunk; the remaining unresolved image
	// triggers the on_anomaly review gate and disables search visibility.
	chunks := []*types.Chunk{{
		ID: "ocr-1", ChunkType: types.ChunkTypeImageOCR, ParentChunkID: "p-1", Content: "ocr text",
	}}
	require.NoError(t, pp.reconcileMultimodalParseReport(ctx, knowledge, chunks, 1, types.DocumentReviewPolicyOnAnomaly))
	require.True(t, knowledge.IsDocumentReviewPending())
	require.Equal(t, "disabled", knowledge.EnableStatus)
}

func TestReviewDraftApprovalChecksTheSavedRevision(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Chunk{}, &types.ChunkRevision{}))
	knowledgeRepo := repository.NewKnowledgeRepository(db)
	chunkRepo := repository.NewChunkRepository(db)
	now := time.Now()
	manifestSHA := strings.Repeat("a", 64)
	knowledge := &types.Knowledge{
		ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", ParseStatus: types.ParseStatusCompleted, EnableStatus: "disabled",
	}
	require.NoError(t, knowledge.SubmitDocumentReviewAttempt(1, manifestSHA, nil, now))
	require.NoError(t, knowledgeRepo.CreateKnowledge(ctx, knowledge))
	chunk := &types.Chunk{
		ID: "text", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", ChunkType: types.ChunkTypeText,
		Content: "source", IsEnabled: true, IndexStatus: "ready",
	}
	require.NoError(t, chunkRepo.CreateChunks(ctx, []*types.Chunk{chunk}))
	svc := &knowledgeService{
		repo: knowledgeRepo, chunkRepo: chunkRepo,
		kbService: &stubKBServiceForReview{kb: &types.KnowledgeBase{ID: "kb"}},
	}
	report, err := svc.GetKnowledgeParseReport(ctx, "doc")
	require.NoError(t, err)
	stale := report.DocumentReview.DraftRevision
	firstEdit := &types.ChunkRevision{
		ID: "edit-1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		ChunkID: "text", Revision: 0, Content: "source", IsEnabled: true, CreatedAt: now,
	}
	chunk.Content = "corrected"
	chunk.ContentRevision = 1
	chunk.IndexStatus = "processing"
	require.NoError(t, chunkRepo.SaveChunkRevision(ctx, chunk, firstEdit, 0))

	approve := func(revision int) error {
		return svc.ReviewKnowledgeDocument(ctx, "doc", 1, manifestSHA, revision, types.DocumentReviewApproved, "checked original", "reviewer")
	}
	requireConflict := func(err error) {
		var conflict *apperrors.AppError
		require.ErrorAs(t, err, &conflict)
		require.Equal(t, apperrors.ErrConflict, conflict.Code)
	}
	requireConflict(approve(stale))
	requireConflict(approve(stale + 1)) // The edited chunk is still synchronizing.
	requireConflict(chunkRepo.DeleteChunk(ctx, 1, "text"))
	require.NoError(t, chunkRepo.UpdateChunkFieldsByIDs(ctx, 1, []string{"text"}, map[string]interface{}{"index_status": "ready"}))
	report, err = svc.GetKnowledgeParseReport(ctx, "doc")
	require.NoError(t, err)
	require.Equal(t, stale+1, report.DocumentReview.DraftRevision)
	require.Equal(t, chunk.ID, report.DocumentReview.History[len(report.DocumentReview.History)-1].ChunkID)

	// Model approval winning the document CAS while the indexing worker is
	// still waiting. An edit from the older view must not enter the approved index.
	current, err := knowledgeRepo.GetKnowledgeByID(ctx, 1, knowledge.ID)
	require.NoError(t, err)
	before := current.Metadata
	require.NoError(t, current.ApplyDocumentReviewDecision(1, manifestSHA, types.DocumentReviewApproved, "reviewer", "checked original", now))
	transition := knowledgeRepo.(reviewTransitionRepository)
	updated, err := transition.UpdateDocumentReview(ctx, current, before)
	require.NoError(t, err)
	require.True(t, updated)
	secondEdit := *firstEdit
	secondEdit.ID = "edit-2"
	secondEdit.Revision = 1
	changed := *chunk
	changed.ContentRevision = 2
	changed.Content = "unchecked edit"
	requireConflict(chunkRepo.SaveChunkRevision(ctx, &changed, &secondEdit, 1))
	stored, err := chunkRepo.GetChunkByID(ctx, 1, chunk.ID)
	require.NoError(t, err)
	require.Equal(t, "corrected", stored.Content)
	require.NoError(t, approve(report.DocumentReview.DraftRevision))
	report, err = svc.GetKnowledgeParseReport(ctx, "doc")
	require.NoError(t, err)
	require.Equal(t, types.DocumentReviewReleasePublished, report.DocumentReview.ReleaseStatus)
	require.Equal(t, "enabled", report.EnableStatus)
	require.Contains(t, report.DocumentReview.History, types.KnowledgeReviewEvent{
		Action: types.DocumentReviewApproved, ActorType: "user", ActorID: "reviewer",
		Attempt: 1, DraftRevision: 1, Reason: "checked original", OccurredAt: now.UTC(),
	})
}

func TestReviewKnowledgeDocumentApprovesAndReembedsAllTextBearingChunks(t *testing.T) {
	tenant := &types.Tenant{
		ID: 1,
		RetrieverEngines: types.RetrieverEngines{Engines: []types.RetrieverEngineParams{{
			RetrieverType:       types.VectorRetrieverType,
			RetrieverEngineType: types.PostgresRetrieverEngineType,
		}}},
	}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1))
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
	engine := &reviewRetrieveEngine{}
	knowledge := &types.Knowledge{
		ID: "k-rev", TenantID: 1, KnowledgeBaseID: "kb-1",
		Title: "Legal PDF", ParseStatus: types.ParseStatusCompleted, EnableStatus: "disabled",
	}
	manifestSHA := strings.Repeat("a", 64)
	require.NoError(t, knowledge.SubmitDocumentReviewAttempt(1, manifestSHA, nil, time.Now().UTC()))

	repo := &reviewServiceKnowledgeRepo{knowledge: knowledge}
	chunks := []*types.Chunk{
		{ID: "c-text", TenantID: 1, KnowledgeID: "k-rev", KnowledgeBaseID: "kb-1", ChunkType: types.ChunkTypeText, Content: "text body", IsEnabled: true},
		{ID: "c-ocr", TenantID: 1, KnowledgeID: "k-rev", KnowledgeBaseID: "kb-1", ChunkType: types.ChunkTypeImageOCR, Content: "ocr body", IsEnabled: true},
		{ID: "c-sum", TenantID: 1, KnowledgeID: "k-rev", KnowledgeBaseID: "kb-1", ChunkType: types.ChunkTypeSummary, Content: "summary body", IsEnabled: true},
	}
	kb := &types.KnowledgeBase{
		ID: "kb-1", TenantID: 1, EmbeddingModelID: "emb-1",
		IndexingStrategy: types.IndexingStrategy{VectorEnabled: true},
	}
	svc := &knowledgeService{
		repo:           repo,
		chunkRepo:      &reviewChunkRepo{chunks: chunks},
		kbService:      &stubKBServiceForReview{kb: kb},
		modelService:   parentChildModelService{embedder: parentChildEmbedder{}},
		retrieveEngine: parentChildRetrieveRegistry{engine: engine},
	}

	require.NoError(t, svc.ReviewKnowledgeDocument(ctx, "k-rev", 1, manifestSHA, 0, types.DocumentReviewApproved, "verified by reviewer", "u-1"))
	require.Equal(t, "enabled", repo.knowledge.EnableStatus)
	require.False(t, repo.knowledge.IsDocumentReviewPending())
	require.Len(t, engine.indexed, 3)

	// Verify GetKnowledgeParseReport loads the persisted manifest artifact.
	manifest := types.DocumentParseManifest{
		SchemaVersion: "1.0",
		Parser:        "builtin",
		Attempt:       1,
		Blocks: []types.ParseBlock{{
			ID: "b-1", Kind: "text", Start: 0, End: 9, Status: types.BlockStatusCompleted, Route: "text",
		}},
	}
	manifest.RebuildReport()
	rawManifest, err := json.Marshal(manifest)
	require.NoError(t, err)
	fileSvc := &reviewArtifactFileSvc{files: map[string]string{"local://m.json": string(rawManifest)}}
	svc.fileSvc = fileSvc
	require.NoError(t, repo.knowledge.SetParseArtifactState(&types.KnowledgeParseArtifactState{
		SchemaVersion: "1.0",
		Attempt:       1,
		Report:        manifest.Report,
		Artifacts:     []types.ParseArtifactRef{{Kind: "parse_manifest", Path: "local://m.json", SHA256: manifestSHA}},
	}))

	report, err := svc.GetKnowledgeParseReport(ctx, "k-rev")
	require.NoError(t, err)
	require.NotNil(t, report.Manifest)
	require.Equal(t, 1, report.Manifest.Report.BlockCount)
	require.Equal(t, types.DocumentReviewApproved, report.DocumentReview.Status)
}

type stubKBServiceForReview struct {
	interfaces.KnowledgeBaseService
	kb *types.KnowledgeBase
}

func (s *stubKBServiceForReview) GetKnowledgeBaseByID(context.Context, string) (*types.KnowledgeBase, error) {
	return s.kb, nil
}

type reviewRetrieveEngine struct {
	chunkIndexWindowEngine
}

func (e *reviewRetrieveEngine) DeleteByChunkIDList(context.Context, []string, int, string) error {
	return nil
}

func TestGetKnowledgeParseReportIncludesStoredImageOCRWithoutChangingEvidence(t *testing.T) {
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(2))
	manifest := types.DocumentParseManifest{SchemaVersion: "1.0", Parser: "docling_layout_experimental", Attempt: 1, Blocks: []types.ParseBlock{{ID: "img", Kind: "image", Start: 10, End: 35, Text: "![image](images/form.jpg)", Status: types.BlockStatusPending, Locator: map[string]interface{}{"type": "pdf", "page": 12, "bbox": []float64{.1, .2, .9, .8}}, Issues: []types.ParseIssue{{Code: "multimodal_required", BlockID: "img"}}}}}
	manifest.RebuildReport()
	raw, err := json.Marshal(manifest)
	require.NoError(t, err)
	k := &types.Knowledge{ID: "image-doc", TenantID: 2, KnowledgeBaseID: "kb", FileHash: "current", ParseStatus: "completed"}
	require.NoError(t, k.SetParseArtifactState(&types.KnowledgeParseArtifactState{SchemaVersion: "1.0", Attempt: 1, Report: manifest.Report, Artifacts: []types.ParseArtifactRef{{Kind: "parse_manifest", Path: "local://m.json", SHA256: "immutable-original"}}}))
	before := append([]byte(nil), k.Metadata...)
	files := &reviewArtifactFileSvc{files: map[string]string{"local://m.json": string(raw)}}
	svc := &knowledgeService{repo: &reviewServiceKnowledgeRepo{knowledge: k}, kbService: &stubKBServiceForReview{kb: &types.KnowledgeBase{ID: "kb"}}, fileSvc: files, chunkRepo: &reviewChunkRepo{chunks: []*types.Chunk{{ChunkType: types.ChunkTypeImageOCR, Content: "NOTICE ARTICLE Il", SourceLocators: types.SourceLocators{{Type: "pdf", Page: 12, BBox: []float64{.1, .2, .9, .8}, SourceHash: "current"}}}}}}
	report, err := svc.GetKnowledgeParseReport(ctx, k.ID)
	require.NoError(t, err)
	require.Equal(t, "NOTICE ARTICLE Il", report.Manifest.Blocks[0].Attributes["ocr_text"])
	require.Equal(t, types.BlockStatusCompleted, report.Manifest.Blocks[0].Status)
	require.Equal(t, "![image](images/form.jpg)", report.Manifest.Blocks[0].Text)
	require.Equal(t, string(before), string(k.Metadata))
	require.Equal(t, string(raw), files.files["local://m.json"])
}
