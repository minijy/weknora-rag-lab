package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type evaluationRecord struct {
	ID        string `gorm:"primaryKey"`
	TenantID  uint64
	StartedAt time.Time
	Payload   string
}

func (evaluationRecord) TableName() string { return "rag_evaluation_runs" }

func createEvaluationRecord(ctx context.Context, db *gorm.DB, detail *types.EvaluationDetail) error {
	if db == nil {
		return nil
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Create(&evaluationRecord{
		ID: detail.Task.ID, TenantID: detail.Task.TenantID,
		StartedAt: detail.Task.StartTime, Payload: string(raw),
	}).Error
}

func saveEvaluationRecord(db *gorm.DB, detail *types.EvaluationDetail) error {
	if db == nil {
		return nil
	}
	raw, err := json.Marshal(detail)
	if err != nil {
		return err
	}
	return db.Model(&evaluationRecord{}).
		Where("tenant_id = ? AND id = ?", detail.Task.TenantID, detail.Task.ID).
		Update("payload", string(raw)).Error
}

func decodeEvaluationRecord(record evaluationRecord) (*types.EvaluationDetail, error) {
	var detail types.EvaluationDetail
	if err := json.Unmarshal([]byte(record.Payload), &detail); err != nil {
		return nil, err
	}
	if detail.Task == nil || detail.Task.ID != record.ID || detail.Task.TenantID != record.TenantID {
		return nil, gorm.ErrRecordNotFound
	}
	return &detail, nil
}

func (e *EvaluationService) EvaluationHistory(ctx context.Context, limit, offset int) ([]types.EvaluationSummary, error) {
	if limit < 1 || limit > 100 {
		limit = 25
	}
	if offset < 0 {
		offset = 0
	}
	rows := []evaluationRecord{}
	err := e.evaluationMemoryStorage.db.WithContext(ctx).
		Where("tenant_id = ?", types.MustTenantIDFromContext(ctx)).
		Order("started_at DESC, id DESC").Limit(limit).Offset(offset).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	result := make([]types.EvaluationSummary, 0, len(rows))
	for _, row := range rows {
		detail, err := decodeEvaluationRecord(row)
		if err != nil {
			return nil, err
		}
		result = append(result, types.EvaluationSummary{Task: detail.Task, Metric: detail.Metric, Quality: detail.Quality})
	}
	return result, nil
}
