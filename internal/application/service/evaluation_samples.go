package service

import (
	"context"
	"encoding/json"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

type evaluationSampleRecord struct {
	TenantID      uint64 `gorm:"primaryKey;autoIncrement:false"`
	RunID         string `gorm:"primaryKey"`
	QuestionIndex int    `gorm:"primaryKey;autoIncrement:false"`
	Payload       string
}

func (evaluationSampleRecord) TableName() string { return "rag_evaluation_samples" }

func saveEvaluationSample(ctx context.Context, db *gorm.DB, task *types.EvaluationTask, sample *types.EvaluationSample) error {
	if db == nil {
		return nil
	}
	raw, err := json.Marshal(sample)
	if err != nil {
		return err
	}
	return db.WithContext(ctx).Create(&evaluationSampleRecord{
		TenantID: task.TenantID, RunID: task.ID, QuestionIndex: sample.Index, Payload: string(raw),
	}).Error
}

func (e *EvaluationService) EvaluationSamples(ctx context.Context, runID string, limit, offset int) ([]types.EvaluationSample, error) {
	if _, err := e.EvaluationResult(ctx, runID); err != nil {
		return nil, err
	}
	db := e.evaluationMemoryStorage.db
	if db == nil {
		return []types.EvaluationSample{}, nil
	}
	var records []evaluationSampleRecord
	if err := db.WithContext(ctx).Where("tenant_id = ? AND run_id = ?", types.MustTenantIDFromContext(ctx), runID).
		Order("question_index ASC").Limit(limit).Offset(offset).Find(&records).Error; err != nil {
		return nil, err
	}
	samples := make([]types.EvaluationSample, 0, len(records))
	for _, record := range records {
		var sample types.EvaluationSample
		if err := json.Unmarshal([]byte(record.Payload), &sample); err != nil {
			return nil, err
		}
		samples = append(samples, sample)
	}
	return samples, nil
}

// evaluationRanks preserves candidate positions, including results outside the evaluation corpus.
func evaluationRanks(results []*types.SearchResult, knowledgeID string) []*int {
	ranks := make([]*int, len(results))
	for i, result := range results {
		if result != nil && result.KnowledgeID == knowledgeID {
			rank := result.ChunkIndex
			ranks[i] = &rank
		}
	}
	return ranks
}
