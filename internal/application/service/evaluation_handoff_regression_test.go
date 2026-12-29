package service

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/service/metric"
	"github.com/Tencent/WeKnora/internal/evaluation"
	"github.com/Tencent/WeKnora/internal/gateways"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestEvaluationKeepsUnmatchedRanks(t *testing.T) {
	ids := rankedPassageIDs([]int{4}, "dataset", []*types.SearchResult{
		{Content: "deadline is thirty days", KnowledgeID: "unrelated", ChunkIndex: 4},
		{Content: "deadline is thirty days", KnowledgeID: "dataset", ChunkIndex: 4},
		{Content: "deadline is thirty days", KnowledgeID: "dataset", ChunkIndex: 4},
	})
	require.Len(t, ids, 3)
	require.Equal(t, 4, ids[1])
	input := &types.MetricInput{RetrievalGT: [][]int{{4}}, RetrievalIDs: ids}
	require.Equal(t, 1.0/3, metric.NewPrecisionMetric().Compute(input))
	require.Equal(t, 0.5, metric.NewMRRMetric().Compute(input))
	require.Equal(t, 1.0/3, metric.NewContextPrecisionMetric(10).Compute(input))
}

func TestEvaluationJudgeRequiresRealEvidenceQuotes(t *testing.T) {
	answer := "The deadline is sixty days."
	evidence := "The deadline is thirty days."
	score, err := evaluation.ScoreClaims(`{"claims":[{"claim":"The deadline is sixty days.","supported":false}]}`, answer, evidence)
	require.NoError(t, err)
	require.Equal(t, 0.0, *score)
	_, err = evaluation.ScoreClaims(`{"claims":[{"claim":"The deadline is sixty days.","supported":true,"evidence":"The deadline is sixty days."}]}`, answer, evidence)
	require.Error(t, err)
	_, err = evaluation.ScoreClaims(`{"claims":[{"claim":"The deadline is sixty days."}]}`, answer, evidence)
	require.Error(t, err)
}

func TestEvaluationHistorySurvivesNewServiceAndIsTenantScoped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "evaluation.db")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	migration, err := os.ReadFile("../../../migrations/sqlite/000056_rag_evaluation_runs.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)
	require.NoError(t, createEvaluationRecord(context.Background(), db, &types.EvaluationDetail{
		Task:   &types.EvaluationTask{ID: "run-a", TenantID: 1},
		Metric: &types.MetricResult{RAGASMetrics: types.RAGASMetrics{Faithfulness: 0.9, FaithfulnessSamples: 2}},
	}))
	reopened, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	store := newEvaluationMemoryStorage()
	store.db = reopened
	service := &EvaluationService{evaluationMemoryStorage: store}
	allowed, err := service.EvaluationHistory(context.WithValue(context.Background(), types.TenantIDContextKey, uint64(1)), 25, 0)
	require.NoError(t, err)
	require.Len(t, allowed, 1)
	require.Equal(t, 0.9, allowed[0].Metric.RAGASMetrics.Faithfulness)
	denied, err := service.EvaluationHistory(context.WithValue(context.Background(), types.TenantIDContextKey, uint64(2)), 25, 0)
	require.NoError(t, err)
	require.Empty(t, denied)
}

func TestEvaluationDatasetKeepsDistractorsAndIsTenantScoped(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "evaluation.db")), &gorm.Config{})
	require.NoError(t, err)
	migration, err := os.ReadFile("../../../migrations/sqlite/000056_rag_evaluation_runs.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)

	owner := types.WithExecutionTenant(t.Context(), 7)
	otherTenant := types.WithExecutionTenant(t.Context(), 12)
	store := &DatasetService{db: db}
	dataset := types.EvaluationDataset{
		Corpus: []string{"Distractor", "The confirmed deadline is 30 days."},
		Questions: []types.EvaluationQuestion{
			{Question: "What is the deadline?", Answer: "30 days", PassageIDs: []int{1}},
			{Question: "Who sets it?", Answer: "Insufficient evidence"},
		},
	}
	id, err := store.SaveEvaluationDataset(owner, dataset)
	require.NoError(t, err)
	service := &EvaluationService{dataset: store}
	pairs, corpus, err := service.loadEvaluationInput(owner, id)
	require.NoError(t, err)
	require.Equal(t, dataset.Corpus, corpus)
	require.Len(t, pairs, 2)
	require.Equal(t, []int{1}, pairs[0].PIDs)
	require.Empty(t, pairs[1].PIDs)
	_, _, err = service.loadEvaluationInput(otherTenant, id)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestEvaluationNoAnswerHasSeparateReleaseMetric(t *testing.T) {
	passing, failing := 1.0, 0.0
	list := MetricList{}
	list.Append(&types.MetricInput{
		RetrievalGT: [][]int{{5}}, RetrievalIDs: []int{5},
		GeneratedTexts: "30 days", GeneratedGT: "30 days", JudgedFaithfulness: &passing,
	})
	list.Append(&types.MetricInput{RetrievalGT: [][]int{{}}, JudgedFaithfulness: &failing})
	result := list.Avg()
	require.Equal(t, 1.0, result.RetrievalMetrics.Recall)
	require.Equal(t, 1.0, result.RAGASMetrics.Faithfulness)
	require.Equal(t, types.NoAnswerMetrics{Total: 1, Judged: 1}, result.NoAnswer)
	config := gateways.DefaultQualityGateConfig()
	config.MinAnswerSimilarity, config.MinAnswerCorrectness = 0, 0
	resultGate := gateways.NewQualityGate(config, nil).Evaluate(t.Context(), result)
	require.False(t, resultGate.Passed)
	require.Contains(t, resultGate.Issues, "no-answer cases passed 0 of 1 (1 judged)")
}

type evaluationModelFixture struct{ interfaces.ModelService }

func (evaluationModelFixture) GetChatModel(context.Context, string) (chat.Chat, error) {
	return evaluationJudgeFixture{}, nil
}

type evaluationJudgeClient = chat.Chat

type evaluationJudgeFixture struct{ evaluationJudgeClient }

func (evaluationJudgeFixture) Chat(_ context.Context, messages []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	var input map[string]string
	if err := json.Unmarshal([]byte(messages[1].Content), &input); err != nil {
		return nil, err
	}
	if input["answer"] == "无法从已有资料确定。" {
		return &types.ChatResponse{Content: `{"claims":[]}`}, nil
	}
	if input["question"] != "How many days?" || input["context"] != "申请期限为三十日。" {
		return nil, fmt.Errorf("judge received incorrect question or evidence")
	}
	return &types.ChatResponse{Content: `{"claims":[{"claim":"Sixty days.","supported":false}]}`}, nil
}

type evaluationSessionFixture struct{ interfaces.SessionService }

func (evaluationSessionFixture) KnowledgeQAByEvent(_ context.Context, m *types.ChatManage, _ []types.EventType) error {
	if m.Query != m.RewriteQuery {
		return fmt.Errorf("evaluation unexpectedly changed the query")
	}
	m.GenerationEvidence = "申请期限为三十日。"
	m.RenderedContexts = "Legacy view not sent to generator."
	switch m.Query {
	case "How many days?":
		m.SearchResult = []*types.SearchResult{{KnowledgeID: "fixture", ChunkIndex: 0}}
		m.ChatResponse = &types.ChatResponse{Content: "Sixty days."}
	case "申请费是多少？":
		m.ChatResponse = &types.ChatResponse{Content: "无法从已有资料确定。"}
	default:
		return fmt.Errorf("unexpected evaluation question")
	}
	return nil
}

func TestEvaluationWorkerChecksGenerationEvidenceAndCleansUp(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "evaluation.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&evaluationDatasetRecord{}))
	ctx := types.WithExecutionTenant(t.Context(), 7)
	datasets := &DatasetService{db: db}
	id, err := datasets.SaveEvaluationDataset(ctx, types.EvaluationDataset{
		Corpus: []string{"申请期限为三十日。"},
		Questions: []types.EvaluationQuestion{
			{Question: "How many days?", Answer: "Thirty days.", PassageIDs: []int{0}},
			{Question: "申请费是多少？", Answer: "无法从已有资料确定。"},
		},
	})
	require.NoError(t, err)
	knowledge := &types.Knowledge{ID: "fixture", TenantID: 7, KnowledgeBaseID: "kb"}
	kb := &evaluationCleanupKB{}
	svc := &EvaluationService{
		dataset: datasets, modelService: evaluationModelFixture{}, sessionService: evaluationSessionFixture{},
		knowledgeService: &evaluationCleanupKnowledge{knowledge: knowledge,
			repo: &evaluationCleanupKnowledgeRepo{knowledge: knowledge}},
		knowledgeBaseService: kb, evaluationMemoryStorage: newEvaluationMemoryStorage(),
	}
	run := &types.EvaluationDetail{
		Task:   &types.EvaluationTask{ID: "run", DatasetID: id, JudgeModelID: "judge"},
		Params: &types.ChatManage{},
	}
	svc.evaluationMemoryStorage.register(run)
	require.NoError(t, svc.EvalDataset(ctx, run, "kb"))
	detail, err := svc.evaluationMemoryStorage.get(run.Task.ID)
	require.NoError(t, err)
	require.Equal(t, 2, detail.Task.Finished)
	require.Equal(t, 1.0, detail.Metric.RetrievalMetrics.Recall)
	require.Equal(t, 1, detail.Metric.RAGASMetrics.FaithfulnessSamples)
	require.Zero(t, detail.Metric.RAGASMetrics.Faithfulness)
	require.Equal(t, types.NoAnswerMetrics{Total: 1, Judged: 1, Passed: 1}, detail.Metric.NoAnswer)
	require.Equal(t, []string{"kb"}, kb.deletedIDs)
}

func TestEvaluationSamplesSurviveReopenAndAreTenantScoped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "samples.db")
	db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	for _, name := range []string{"000056_rag_evaluation_runs", "000057_rag_evaluation_samples"} {
		migration, err := os.ReadFile("../../../migrations/sqlite/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(migration)).Error)
	}
	owner := types.WithExecutionTenant(t.Context(), 7)
	other := types.WithExecutionTenant(t.Context(), 12)
	task := &types.EvaluationTask{ID: "run", TenantID: 7}
	require.NoError(t, createEvaluationRecord(owner, db, &types.EvaluationDetail{Task: task}))
	passageID := 0
	sample := &types.EvaluationSample{
		Index: 0, Question: "What is the deadline?", Answer: "Thirty days.", Reference: "30 days",
		RecallRanks: []*int{nil, &passageID},
		Evidence:    []types.EvaluationEvidence{{ChunkID: "source", Text: "申请期限为三十日。"}},
	}
	require.NoError(t, saveEvaluationSample(owner, db, task, sample))
	require.NoError(t, saveEvaluationSample(owner, db, task, &types.EvaluationSample{Index: 1, FailureStage: "question_answering"}))

	reopened, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
	require.NoError(t, err)
	store := newEvaluationMemoryStorage()
	store.db = reopened
	svc := &EvaluationService{evaluationMemoryStorage: store}
	rows, err := svc.EvaluationSamples(owner, task.ID, 1, 0)
	require.NoError(t, err)
	require.Equal(t, []types.EvaluationSample{*sample}, rows)
	rows, err = svc.EvaluationSamples(owner, task.ID, 1, 1)
	require.NoError(t, err)
	require.Equal(t, "question_answering", rows[0].FailureStage)
	_, err = svc.EvaluationSamples(other, task.ID, 1, 0)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}
