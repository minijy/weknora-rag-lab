package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service/retriever"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
)

type knowledgeReviewQueueRepository interface {
	ListKnowledgeReviewQueue(ctx context.Context, tenantID uint64, kbID string, limit, offset int) ([]*types.Knowledge, error)
}

// KnowledgeParseReportResponse combines compact parse/review metadata with the
// full persisted DocumentParseManifest when available in object storage.
type KnowledgeParseReportResponse struct {
	KnowledgeID    string                             `json:"knowledge_id"`
	ParseStatus    string                             `json:"parse_status"`
	EnableStatus   string                             `json:"enable_status"`
	ParseArtifacts *types.KnowledgeParseArtifactState `json:"parse_artifacts,omitempty"`
	DocumentReview *types.KnowledgeReviewState        `json:"document_review,omitempty"`
	Manifest       *types.DocumentParseManifest       `json:"manifest,omitempty"`
}

// GetKnowledgeParseReport loads the parse quality report, review state, and
// persisted manifest for one knowledge item.
func (s *knowledgeService) GetKnowledgeParseReport(
	ctx context.Context,
	id string,
) (*KnowledgeParseReportResponse, error) {
	tenantID := types.MustTenantIDFromContext(ctx)
	knowledge, err := s.repo.GetKnowledgeByID(ctx, tenantID, id)
	if err != nil {
		return nil, err
	}
	artifacts, err := knowledge.ParseArtifactState()
	if err != nil {
		return nil, err
	}
	review, err := knowledge.DocumentReviewState()
	if err != nil {
		return nil, err
	}
	resp := &KnowledgeParseReportResponse{
		KnowledgeID:    knowledge.ID,
		ParseStatus:    knowledge.ParseStatus,
		EnableStatus:   knowledge.EnableStatus,
		ParseArtifacts: artifacts,
		DocumentReview: review,
	}
	if artifacts != nil && s.kbService != nil {
		for _, art := range artifacts.Artifacts {
			if art.Kind != "parse_manifest" || art.Path == "" {
				continue
			}
			kb, kbErr := s.kbService.GetKnowledgeBaseByID(ctx, knowledge.KnowledgeBaseID)
			if kbErr != nil {
				break
			}
			fileSvc := s.resolveFileServiceForPath(ctx, kb, art.Path)
			if fileSvc == nil {
				break
			}
			rc, readErr := fileSvc.GetFile(ctx, art.Path)
			if readErr != nil {
				break
			}
			raw, _ := io.ReadAll(io.LimitReader(rc, types.MaxParseManifestBytes+1))
			_ = rc.Close()
			if len(raw) > 0 && len(raw) <= types.MaxParseManifestBytes {
				var manifest types.DocumentParseManifest
				if json.Unmarshal(raw, &manifest) == nil {
					manifest.RebuildReport()
					if manifest.FileType == "pdf" && manifest.Attempt == artifacts.Attempt {
						for _, ref := range manifest.Artifacts {
							if ref.Kind != types.ParseBlockOffsetArtifact || ref.Path == "" || ref.SHA256 == "" {
								continue
							}
							bodyStore := s.resolveFileServiceForPath(ctx, kb, ref.Path)
							if bodyStore != nil {
								if body, err := bodyStore.GetFile(ctx, ref.Path); err == nil {
									content, err := io.ReadAll(io.LimitReader(body, types.MaxParseManifestBytes+1))
									_ = body.Close()
									if err == nil && len(content) <= types.MaxParseManifestBytes &&
										fmt.Sprintf("%x", sha256.Sum256(content)) == ref.SHA256 {
										populateReviewExcerpts(manifest.Blocks, []rune(string(content)))
									}
								}
							}
							break
						}
					}
					resp.Manifest = &manifest
				}
			}
			break
		}
	}
	// Overlay current saved OCR/caption evidence for this tenant and attempt.
	// Legacy documents need no reparse or model call; stored approval hashes stay intact.
	if resp.Manifest != nil && artifacts != nil && resp.Manifest.Attempt == artifacts.Attempt &&
		resp.Manifest.Report.CountsByKind["image"] > 0 && s.chunkRepo != nil {
		chunks, chunkErr := s.chunkRepo.ListChunksByKnowledgeIDAndTypes(ctx, tenantID, knowledge.ID,
			[]types.ChunkType{types.ChunkTypeText, types.ChunkTypeImageOCR, types.ChunkTypeImageCaption})
		if chunkErr != nil {
			return nil, chunkErr
		}
		attachStoredImageOCR(resp.Manifest.Blocks, chunks, knowledge.FileHash)
		projected := *artifacts
		projected.Report = resp.Manifest.Report
		projected.Report.CountsByStatus = make(map[string]int, len(resp.Manifest.Report.CountsByStatus))
		for key, value := range resp.Manifest.Report.CountsByStatus {
			projected.Report.CountsByStatus[key] = value
		}
		projected.MultimodalResolvedBlocks = 0
		finished := knowledge.ParseStatus == "completed"
		resolved := applyMultimodalRegionResolution(&projected, resp.Manifest.Blocks, chunks, knowledge.FileHash, finished)
		for i := range resp.Manifest.Blocks {
			b := &resp.Manifest.Blocks[i]
			if b.Kind != "image" || b.Status != types.BlockStatusPending {
				continue
			}
			b.Issues = removeResolvedMultimodalIssues(b.Issues)
			if resolved[b.ID] {
				b.Status = types.BlockStatusCompleted
			} else {
				for _, issue := range projected.Report.Issues {
					if issue.BlockID == b.ID && (issue.Code == "multimodal_required" || issue.Code == "image_processing_unresolved") {
						b.Issues = append(b.Issues, issue)
					}
				}
			}
		}
		resp.Manifest.RebuildReport()
		projected.Report = resp.Manifest.Report
		resp.ParseArtifacts = &projected
	}
	return resp, nil
}

// Excerpts are display-only. The approved snapshot remains the stored manifest.
func populateReviewExcerpts(blocks []types.ParseBlock, content []rune) {
	remaining := 512_000
	for i := range blocks {
		block := &blocks[i]
		if block.Text != "" || block.Start < 0 || block.Start >= block.End || block.End > len(content) {
			continue
		}
		length := min(block.End-block.Start, 4_000, remaining)
		if length == 0 {
			break
		}
		block.Text = string(content[block.Start : block.Start+length])
		if length < block.End-block.Start {
			block.Text += "…"
		}
		remaining -= length
	}
}

// ListKnowledgeReviewQueue returns the currently pending human review rows.
func (s *knowledgeService) ListKnowledgeReviewQueue(
	ctx context.Context, kbID string, limit, offset int,
) ([]*types.Knowledge, error) {
	queueRepo, ok := s.repo.(knowledgeReviewQueueRepository)
	if !ok {
		return nil, errors.New("knowledge repository does not support review queue queries")
	}
	return queueRepo.ListKnowledgeReviewQueue(ctx, types.MustTenantIDFromContext(ctx), kbID, limit, offset)
}

// ReviewKnowledgeDocument records a reviewer decision for one parse attempt
// and draft revision. Approval rebuilds retrieval entries from the stored chunks before
// making the knowledge row enabled.
func (s *knowledgeService) ReviewKnowledgeDocument(
	ctx context.Context,
	id string,
	attempt int,
	manifestSHA256 string,
	draftRevision int,
	decision string,
	reason string,
	reviewerID string,
) error {
	tenantID := types.MustTenantIDFromContext(ctx)
	knowledge, err := s.repo.GetKnowledgeByID(ctx, tenantID, id)
	if err != nil {
		return err
	}
	if knowledge.ParseStatus != types.ParseStatusCompleted {
		return apperrors.NewConflictError(fmt.Sprintf("document must finish parsing before review (parse_status=%s)", knowledge.ParseStatus))
	}
	before := knowledge.Metadata
	prior, err := knowledge.DocumentReviewState()
	if err != nil {
		return err
	}
	if prior != nil && prior.DraftRevision != draftRevision {
		return apperrors.NewConflictError("review draft changed; refresh and inspect the current draft")
	}
	if decision == types.DocumentReviewApproved && prior != nil &&
		prior.Attempt == attempt && prior.ManifestSHA256 == manifestSHA256 &&
		prior.Status == decision && prior.ReleaseStatus == types.DocumentReviewReleasePublished {
		return nil
	}
	if err := knowledge.ApplyDocumentReviewDecision(
		attempt, manifestSHA256, decision, reviewerID, reason, time.Now().UTC(),
	); err != nil {
		return apperrors.NewBadRequestError(err.Error())
	}
	if decision == types.DocumentReviewApproved {
		state, err := knowledge.DocumentReviewState()
		if err != nil {
			return err
		}
		state.ReleaseLanguage = types.LanguageFromContextOrDefault(ctx)
		if err := knowledge.SetDocumentReviewState(state); err != nil {
			return err
		}
	}
	knowledge.EnableStatus = "disabled"
	if err := s.saveReviewTransition(ctx, knowledge, before); err != nil {
		return err
	}
	if decision != types.DocumentReviewApproved {
		return nil
	}
	state, err := knowledge.DocumentReviewState()
	if err != nil {
		return err
	}
	payload := reviewPublicationFor(knowledge, state)
	if s.task == nil {
		if err := s.publishReviewedDocument(ctx, payload); err != nil {
			return s.recordReviewPublishFailure(ctx, payload, err)
		}
		return nil
	}
	if err := enqueueReviewPublication(s.task, payload); err != nil && !errors.Is(err, asynq.ErrTaskIDConflict) {
		// Approval is committed. Keep the intent eligible for automatic
		// recovery instead of making a queue outage a terminal failure.
		logger.Warnf(ctx, "review publication %s awaits queue recovery: %v", id, err)
	}
	return nil
}

type reviewPublishPayload struct {
	TenantID       uint64 `json:"tenant_id"`
	KnowledgeID    string `json:"knowledge_id"`
	Attempt        int    `json:"attempt"`
	ManifestSHA256 string `json:"manifest_sha256"`
	Language       string `json:"language,omitempty"`
	Generation     *int   `json:"generation,omitempty"`
}

func reviewPublicationFor(k *types.Knowledge, state *types.KnowledgeReviewState) reviewPublishPayload {
	generation := 0
	for _, event := range state.History {
		if event.Action == "publish_failed" && event.Attempt == state.Attempt {
			generation++
		}
	}
	return reviewPublishPayload{
		TenantID: k.TenantID, KnowledgeID: k.ID, Attempt: state.Attempt,
		ManifestSHA256: state.ManifestSHA256, Language: state.ReleaseLanguage, Generation: &generation,
	}
}

func (p reviewPublishPayload) taskID() string {
	generation := 0
	if p.Generation != nil {
		generation = *p.Generation
	}
	return fmt.Sprintf("review-%d-%s-%d-%s-%d", p.TenantID, p.KnowledgeID, p.Attempt, p.ManifestSHA256, generation)
}

func enqueueReviewPublication(queue interfaces.TaskEnqueuer, payload reviewPublishPayload) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	_, err = queue.Enqueue(asynq.NewTask(types.TypeKnowledgeReviewPublish, raw,
		asynq.Queue(types.QueueMaintenance), asynq.MaxRetry(4), asynq.Timeout(30*time.Minute),
		asynq.TaskID(payload.taskID())))
	return err
}

type reviewTransitionRepository interface {
	UpdateDocumentReview(ctx context.Context, knowledge *types.Knowledge, previous types.JSON) (bool, error)
}

func (s *knowledgeService) saveReviewTransition(ctx context.Context, knowledge *types.Knowledge, previous types.JSON) error {
	if repo, ok := s.repo.(reviewTransitionRepository); ok {
		updated, err := repo.UpdateDocumentReview(ctx, knowledge, previous)
		if err != nil {
			return err
		}
		if !updated {
			return apperrors.NewConflictError("document changed; refresh its current review")
		}
		return nil
	}
	return s.repo.UpdateKnowledge(ctx, knowledge)
}

// KnowledgeReviewPublishHandler adapts the knowledge service for both worker modes.
func KnowledgeReviewPublishHandler(svc any) func(context.Context, *asynq.Task) error {
	return func(ctx context.Context, task *asynq.Task) error {
		s, ok := svc.(*knowledgeService)
		if !ok {
			return fmt.Errorf("review publisher unavailable: %w", asynq.SkipRetry)
		}
		var payload reviewPublishPayload
		if err := json.Unmarshal(task.Payload(), &payload); err != nil {
			return fmt.Errorf("decode review publication: %v: %w", err, asynq.SkipRetry)
		}
		ctx = types.WithExecutionTenant(ctx, payload.TenantID)
		ctx = context.WithValue(ctx, types.LanguageContextKey, payload.Language)
		err := s.runReviewPublication(ctx, payload)
		if err != nil && isFinalAsynqAttempt(ctx) {
			failureCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			return s.recordReviewPublishFailure(failureCtx, payload, err)
		}
		return err
	}
}

func (s *knowledgeService) runReviewPublication(ctx context.Context, p reviewPublishPayload) error {
	tenant, err := s.tenantRepo.GetTenantByID(ctx, p.TenantID)
	if err != nil {
		return err
	}
	return s.publishReviewedDocument(context.WithValue(ctx, types.TenantInfoContextKey, tenant), p)
}

func (s *knowledgeService) loadReviewPublication(ctx context.Context, p reviewPublishPayload) (*types.Knowledge, error) {
	k, err := s.repo.GetKnowledgeByID(ctx, p.TenantID, p.KnowledgeID)
	if errors.Is(err, repository.ErrKnowledgeNotFound) || (err == nil && k == nil) {
		return nil, nil
	}
	if err != nil || k.ParseStatus != types.ParseStatusCompleted {
		return nil, err
	}
	state, err := k.DocumentReviewState()
	if err != nil || state == nil || state.Status != types.DocumentReviewApproved ||
		state.Attempt != p.Attempt || state.ManifestSHA256 != p.ManifestSHA256 ||
		state.ReleaseStatus != types.DocumentReviewReleasePublishing {
		return nil, err
	}
	if p.Generation != nil && *p.Generation != *reviewPublicationFor(k, state).Generation {
		return nil, nil
	}
	return k, nil
}

func (s *knowledgeService) recordReviewPublishFailure(ctx context.Context, p reviewPublishPayload, cause error) error {
	k, err := s.loadReviewPublication(ctx, p)
	if err != nil || k == nil {
		return errors.Join(cause, err)
	}
	before := k.Metadata
	if err := k.SetDocumentReviewReleaseState(types.DocumentReviewReleaseFailed, cause.Error(), time.Now().UTC()); err != nil {
		return errors.Join(cause, err)
	}
	return errors.Join(cause, s.saveReviewTransition(ctx, k, before))
}

func (s *knowledgeService) publishReviewedDocument(ctx context.Context, p reviewPublishPayload) error {
	k, err := s.loadReviewPublication(ctx, p)
	if err != nil || k == nil {
		return err
	}
	if err := s.reembedKnowledgeForReview(ctx, k, p); err != nil {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		current, stateErr := s.loadReviewPublication(cleanupCtx, p)
		if stateErr == nil && current != nil {
			stateErr = s.clearReviewRetrievalIndex(cleanupCtx, current)
		}
		return fmt.Errorf("publish retrieval index: %w", errors.Join(err, stateErr))
	}
	current, err := s.loadReviewPublication(ctx, p)
	if err != nil || current == nil {
		return err
	}
	if err := s.enqueueReviewedDerivedIndexes(ctx, current, p.Attempt); err != nil {
		return err
	}
	before := current.Metadata
	if err := current.SetDocumentReviewReleaseState(types.DocumentReviewReleasePublished, "", time.Now().UTC()); err != nil {
		return err
	}
	current.EnableStatus = "enabled"
	return s.saveReviewTransition(ctx, current, before)
}

func (s *knowledgeService) clearReviewRetrievalIndex(ctx context.Context, k *types.Knowledge) error {
	kb, err := s.kbService.GetKnowledgeBaseByID(ctx, k.KnowledgeBaseID)
	if err != nil || kb == nil || !kb.NeedsEmbeddingModel() {
		return err
	}
	model, err := s.modelService.GetEmbeddingModel(ctx, kb.EmbeddingModelID)
	if err != nil {
		return err
	}
	engine, err := retriever.CreateRetrieveEngineForKB(ctx, s.retrieveEngine, s.ownership, k.TenantID, kb.VectorStoreID)
	if err != nil {
		return err
	}
	return engine.DeleteByKnowledgeIDList(ctx, []string{k.ID}, model.GetDimensions(), kb.Type)
}

// Submit derived indexing only after approval and the primary index write.
func (s *knowledgeService) enqueueReviewedDerivedIndexes(ctx context.Context, k *types.Knowledge, attempt int) error {
	kb, err := s.kbService.GetKnowledgeBaseByID(ctx, k.KnowledgeBaseID)
	if err != nil {
		return err
	}
	if kb == nil {
		return errors.New("knowledge base unavailable for review publication")
	}
	overrides, err := k.ProcessOverrides()
	if err != nil {
		return err
	}
	effective := ResolveProcessConfig(kb, overrides)
	if !effective.GraphEnabled && !kb.IsWikiAutoGenerateEnabled() {
		return nil
	}
	if s.task == nil {
		return errors.New("derived indexes require a task queue")
	}
	chunks, err := s.chunkRepo.ListChunksByKnowledgeIDAndTypes(ctx, k.TenantID, k.ID,
		[]types.ChunkType{types.ChunkTypeText, types.ChunkTypeImageOCR, types.ChunkTypeImageCaption})
	if err != nil {
		return err
	}
	if effective.GraphEnabled {
		for i, chunk := range selectGraphChunks(chunks) {
			if !chunk.IsEnabled {
				continue
			}
			taskID := fmt.Sprintf("review-graph-%s-%d-%s", k.ID, attempt, chunk.ID)
			_, err := NewChunkExtractTask(ctx, s.task, k.TenantID, chunk.ID, kb.SummaryModelID, k.ID,
				attempt, i, asynq.TaskID(taskID), asynq.Retention(24*time.Hour))
			if err != nil && !errors.Is(err, asynq.ErrTaskIDConflict) {
				return fmt.Errorf("enqueue reviewed graph chunk: %w", err)
			}
		}
	}
	if kb.IsWikiAutoGenerateEnabled() && len(chunks) > 0 {
		if s.taskPendingRepo == nil {
			return errors.New("reviewed Wiki ingestion requires a durable queue")
		}
		_, err := EnqueueWikiIngest(withAttempt(ctx, attempt), s.task, s.taskPendingRepo, k.TenantID, kb.ID, k.ID)
		return err
	}
	return nil
}

func (s *knowledgeService) reembedKnowledgeForReview(ctx context.Context, knowledge *types.Knowledge, p reviewPublishPayload) error {
	if knowledge == nil {
		return nil
	}
	kb, err := s.kbService.GetKnowledgeBaseByID(ctx, knowledge.KnowledgeBaseID)
	if err != nil {
		return err
	}
	if kb == nil || !kb.NeedsEmbeddingModel() {
		return nil
	}
	if kb.Type == types.KnowledgeBaseTypeFAQ {
		return s.reembedKnowledge(ctx, knowledge.ID)
	}
	tenantID := types.MustTenantIDFromContext(ctx)
	chunks, err := s.chunkRepo.ListChunksByKnowledgeIDAndTypes(
		ctx,
		tenantID,
		knowledge.ID,
		[]types.ChunkType{
			types.ChunkTypeText,
			types.ChunkTypeImageOCR,
			types.ChunkTypeImageCaption,
			types.ChunkTypeSummary,
		},
	)
	if err != nil {
		return err
	}
	return s.reembedWindows(ctx, tenantID, chunks, func(window []*types.Chunk) error {
		current, err := s.loadReviewPublication(ctx, p)
		if err != nil || current == nil {
			return err
		}
		indexErr := s.updateChunkVector(ctx, kb.ID, window)
		// A reparse can replace the chunk rows while embedding is in flight.
		// Any obsolete writes must be removed by chunk ID, since clearing
		// the whole document could delete the replacement attempt's index.
		checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		current, err = s.loadReviewPublication(checkCtx, p)
		if err != nil || current != nil {
			return errors.Join(indexErr, err)
		}
		return errors.Join(indexErr, s.clearSupersededReviewChunks(checkCtx, kb, tenantID, window))
	})
}

func (s *knowledgeService) clearSupersededReviewChunks(
	ctx context.Context, kb *types.KnowledgeBase, tenantID uint64, window []*types.Chunk,
) error {
	ids := make([]string, 0, len(window))
	for _, chunk := range window {
		ids = append(ids, chunk.ID)
	}
	present, err := s.chunkRepo.ListChunksByID(ctx, tenantID, ids)
	if err != nil {
		return err
	}
	active := make(map[string]bool, len(present))
	for _, chunk := range present {
		active[chunk.ID] = true
	}
	obsolete := ids[:0]
	for _, id := range ids {
		if !active[id] {
			obsolete = append(obsolete, id)
		}
	}
	if len(obsolete) == 0 {
		return nil
	}
	model, err := s.modelService.GetEmbeddingModel(ctx, kb.EmbeddingModelID)
	if err != nil {
		return err
	}
	engine, err := retriever.CreateRetrieveEngineForKB(ctx, s.retrieveEngine, s.ownership, tenantID, kb.VectorStoreID)
	if err != nil {
		return err
	}
	return engine.DeleteByChunkIDList(ctx, obsolete, model.GetDimensions(), kb.Type)
}
