package service

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"gorm.io/gorm"
)

// RecoverReviewPublications recreates queue entries from committed approvals.
// Standard and Lite workers deduplicate against the same stable task ID.
func (h *HousekeepingService) RecoverReviewPublications(ctx context.Context) {
	if h.db == nil || h.task == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	query := h.db.WithContext(ctx).Model(&types.Knowledge{}).
		Select("knowledges.id", "knowledges.tenant_id", "knowledges.knowledge_base_id", "knowledges.metadata").
		Where("knowledges.parse_status = ? AND knowledges.enable_status = ?", types.ParseStatusCompleted, "disabled").
		Where(`EXISTS (SELECT 1 FROM knowledge_bases kb WHERE kb.id = knowledges.knowledge_base_id
			AND kb.tenant_id = knowledges.tenant_id AND kb.deleted_at IS NULL)
		AND EXISTS (SELECT 1 FROM tenants t WHERE t.id = knowledges.tenant_id AND t.deleted_at IS NULL)`)
	const reviewPath = "$._document_review_v1.release_status"
	if h.db.Dialector.Name() == "postgres" {
		query = query.Where("metadata::jsonb #>> '{_document_review_v1,release_status}' = ?", types.DocumentReviewReleasePublishing)
	} else {
		query = query.Where("json_extract(CASE WHEN json_valid(metadata) THEN metadata END, ?) = ?", reviewPath, types.DocumentReviewReleasePublishing)
	}

	reviewRepo, _ := repository.NewKnowledgeRepository(h.db).(reviewTransitionRepository)
	runtimeInspector, _ := h.inspector.(interfaces.RuntimeTaskInspector)
	const pageSize = 100
	query = query.Session(&gorm.Session{})
	var cursor string
	for ctx.Err() == nil {
		var rows []types.Knowledge
		if err := query.Where("knowledges.id > ?", cursor).
			Order("knowledges.id ASC").Limit(pageSize).Find(&rows).Error; err != nil {
			logger.Warnf(ctx, "review publication recovery scan failed: %v", err)
			return
		}
		for i := range rows {
			if ctx.Err() != nil {
				return
			}
			k := &rows[i]
			state, err := k.DocumentReviewState()
			if err != nil || state == nil || state.Status != types.DocumentReviewApproved ||
				state.Attempt <= 0 || state.ManifestSHA256 == "" {
				continue
			}
			payload := reviewPublicationFor(k, state)
			err = enqueueReviewPublication(h.task, payload)
			switch {
			case err == nil:
				logger.Infof(ctx, "recovered review publication for %s (attempt %d)", k.ID, state.Attempt)
			case errors.Is(err, asynq.ErrTaskIDConflict):
				// An archived task can still reserve its ID if the final
				// worker failed to persist its failure state.
				if runtimeInspector != nil && reviewRepo != nil {
					reconcileArchivedReview(ctx, runtimeInspector, reviewRepo, k, payload.taskID())
				}
			default:
				logger.Warnf(ctx, "review publication recovery enqueue failed for %s: %v", k.ID, err)
				return // The next sweep can retry after the queue recovers.
			}
		}
		if len(rows) < pageSize {
			return
		}
		cursor = rows[len(rows)-1].ID
	}
}

func reconcileArchivedReview(ctx context.Context, inspector interfaces.RuntimeTaskInspector,
	repo reviewTransitionRepository, k *types.Knowledge, taskID string,
) {
	task, _, err := inspector.GetRuntimeTask(ctx, types.QueueMaintenance, taskID)
	if err != nil || task == nil || task.Type != types.TypeKnowledgeReviewPublish || task.State != types.RuntimeTaskArchived {
		return
	}
	previous := k.Metadata
	reason := task.LastError
	if reason == "" {
		reason = "publication task exhausted its retries"
	}
	k.EnableStatus = "disabled"
	if err := k.SetDocumentReviewReleaseState(types.DocumentReviewReleaseFailed, reason, time.Now().UTC()); err != nil {
		logger.Warnf(ctx, "restore archived review failure for %s: %v", k.ID, err)
		return
	}
	if _, err := repo.UpdateDocumentReview(ctx, k, previous); err != nil {
		logger.Warnf(ctx, "persist archived review failure for %s: %v", k.ID, err)
	}
}
