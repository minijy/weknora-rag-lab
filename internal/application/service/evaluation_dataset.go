package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type evaluationDatasetRecord struct {
	ID        string `gorm:"primaryKey"`
	TenantID  uint64
	CreatedAt time.Time
	Payload   string
}

func (evaluationDatasetRecord) TableName() string { return "rag_evaluation_datasets" }

func (d *DatasetService) SaveEvaluationDataset(ctx context.Context, dataset types.EvaluationDataset) (string, error) {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 || d.db == nil {
		return "", errors.New("dataset storage requires an active tenant")
	}
	if _, err := datasetPairs(dataset); err != nil {
		return "", werrors.NewBadRequestError(err.Error())
	}
	payload, err := json.Marshal(dataset)
	if err != nil {
		return "", err
	}
	row := evaluationDatasetRecord{ID: uuid.NewString(), TenantID: tenant, CreatedAt: time.Now(), Payload: string(payload)}
	return row.ID, d.db.WithContext(ctx).Create(&row).Error
}

func (d *DatasetService) GetEvaluationDataset(ctx context.Context, id string) (types.EvaluationDataset, error) {
	var result types.EvaluationDataset
	var row evaluationDatasetRecord
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 || d.db == nil {
		return result, gorm.ErrRecordNotFound
	}
	if err := d.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenant, id).First(&row).Error; err != nil {
		return result, err
	}
	err := json.Unmarshal([]byte(row.Payload), &result)
	return result, err
}

func datasetPairs(dataset types.EvaluationDataset) ([]*types.QAPair, error) {
	if len(dataset.Corpus) == 0 || len(dataset.Corpus) > 20000 || len(dataset.Questions) == 0 || len(dataset.Questions) > 1000 {
		return nil, errors.New("dataset requires 1–20000 passages and 1–1000 questions")
	}
	for i, passage := range dataset.Corpus {
		if strings.TrimSpace(passage) == "" || len(passage) > 1<<20 {
			return nil, fmt.Errorf("invalid corpus passage at index %d", i)
		}
	}
	result := make([]*types.QAPair, 0, len(dataset.Questions))
	for i, entry := range dataset.Questions {
		if strings.TrimSpace(entry.Question) == "" || strings.TrimSpace(entry.Answer) == "" {
			return nil, fmt.Errorf("question %d requires query and expected answer", i)
		}
		pair := &types.QAPair{QID: i, AID: i, Question: entry.Question, Answer: entry.Answer, PIDs: entry.PassageIDs}
		seen := make(map[int]bool)
		for _, id := range entry.PassageIDs {
			if id < 0 || id >= len(dataset.Corpus) || seen[id] {
				return nil, fmt.Errorf("question %d has an invalid or repeated passage index", i)
			}
			seen[id] = true
			pair.Passages = append(pair.Passages, dataset.Corpus[id])
		}
		result = append(result, pair)
	}
	return result, nil
}

func (e *EvaluationService) loadEvaluationInput(ctx context.Context, id string) ([]*types.QAPair, []string, error) {
	if store, ok := e.dataset.(interfaces.EvaluationDatasetStore); ok && id != "default" {
		dataset, err := store.GetEvaluationDataset(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		pairs, err := datasetPairs(dataset)
		return pairs, dataset.Corpus, err
	}
	pairs, err := e.dataset.GetDatasetByID(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	return pairs, getPassageList(pairs), nil
}
