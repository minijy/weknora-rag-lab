package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/evaluation"
	"github.com/Tencent/WeKnora/internal/gateways"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"golang.org/x/sync/errgroup"
	"gorm.io/gorm"
)

/*
corpus: pid -> content
queries: qid -> content
answers: aid -> content
qrels: qid -> pid
arels: qid -> aid
*/

// EvaluationService handles evaluation tasks for knowledge base and chat models
type EvaluationService struct {
	config               *config.Config                  // Application configuration
	dataset              interfaces.DatasetService       // Service for dataset operations
	knowledgeBaseService interfaces.KnowledgeBaseService // Service for knowledge base operations
	knowledgeService     interfaces.KnowledgeService     // Service for knowledge operations
	sessionService       interfaces.SessionService       // Service for chat sessions
	modelService         interfaces.ModelService         // Service for model operations

	evaluationMemoryStorage *evaluationMemoryStorage // In-memory storage for evaluation tasks
}

func NewEvaluationService(
	config *config.Config,
	dataset interfaces.DatasetService,
	knowledgeBaseService interfaces.KnowledgeBaseService,
	knowledgeService interfaces.KnowledgeService,
	sessionService interfaces.SessionService,
	modelService interfaces.ModelService,
	db *gorm.DB,
) interfaces.EvaluationService {
	evaluationMemoryStorage := newEvaluationMemoryStorage()
	evaluationMemoryStorage.db = db
	return &EvaluationService{
		config:                  config,
		dataset:                 dataset,
		knowledgeBaseService:    knowledgeBaseService,
		knowledgeService:        knowledgeService,
		sessionService:          sessionService,
		modelService:            modelService,
		evaluationMemoryStorage: evaluationMemoryStorage,
	}
}

// evaluationMemoryStorage stores evaluation tasks in memory with thread-safe access
type evaluationMemoryStorage struct {
	db    *gorm.DB
	store map[string]*types.EvaluationDetail // Map of taskID to evaluation details
	mu    *sync.RWMutex                      // Read-write lock for concurrent access
}

func newEvaluationMemoryStorage() *evaluationMemoryStorage {
	res := &evaluationMemoryStorage{
		store: make(map[string]*types.EvaluationDetail),
		mu:    &sync.RWMutex{},
	}
	return res
}

func (e *evaluationMemoryStorage) register(params *types.EvaluationDetail) {
	e.mu.Lock()
	defer e.mu.Unlock()
	logger.Infof(context.Background(), "Registering evaluation task: %s", params.Task.ID)
	e.store[params.Task.ID] = params
}

func (e *evaluationMemoryStorage) get(taskID string) (*types.EvaluationDetail, error) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	logger.Infof(context.Background(), "Getting evaluation task: %s", taskID)
	res, ok := e.store[taskID]
	if !ok {
		return nil, errors.New("task not found")
	}
	snapshot := *res
	task := *res.Task
	snapshot.Task = &task
	return &snapshot, nil
}

func (e *evaluationMemoryStorage) remove(taskID string) {
	if e.db == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.store, taskID)
}

func (e *evaluationMemoryStorage) update(taskID string, fn func(params *types.EvaluationDetail)) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	params, ok := e.store[taskID]
	if !ok {
		return errors.New("task not found")
	}
	next := *params
	task := *params.Task
	next.Task = &task
	fn(&next)
	if err := saveEvaluationRecord(e.db, &next); err != nil {
		return err
	}
	e.store[task.ID] = &next
	return nil
}

func (e *EvaluationService) EvaluationResult(ctx context.Context, taskID string) (*types.EvaluationDetail, error) {
	logger.Info(ctx, "Start getting evaluation result")
	logger.Infof(ctx, "Task ID: %s", taskID)

	tenantID := types.MustTenantIDFromContext(ctx)
	detail, err := e.evaluationMemoryStorage.get(taskID)
	if err != nil && e.evaluationMemoryStorage.db != nil {
		var row evaluationRecord
		err = e.evaluationMemoryStorage.db.WithContext(ctx).
			Where("tenant_id = ? AND id = ?", tenantID, taskID).First(&row).Error
		if err == nil {
			detail, err = decodeEvaluationRecord(row)
		}
	}
	if err != nil {
		logger.Errorf(ctx, "Failed to get evaluation task: %v", err)
		return nil, err
	}

	logger.Infof(
		ctx,
		"Checking tenant ID match, task tenant ID: %d, current tenant ID: %d",
		detail.Task.TenantID, tenantID,
	)

	if tenantID != detail.Task.TenantID {
		logger.Error(ctx, "Tenant ID mismatch")
		return nil, errors.New("tenant ID does not match")
	}

	logger.Info(ctx, "Evaluation result retrieved successfully")
	return detail, nil
}

// Evaluation starts a new evaluation task with given parameters
// datasetID: ID of the dataset to evaluate against
// knowledgeBaseID: ID of the knowledge base to use (empty to create new)
// chatModelID: ID of the chat model to evaluate
// rerankModelID: ID of the rerank model to evaluate
func (e *EvaluationService) Evaluation(ctx context.Context,
	datasetID string, knowledgeBaseID string, chatModelID string, rerankModelID string,
) (*types.EvaluationDetail, error) {
	logger.Info(ctx, "Start evaluation")
	logger.Infof(ctx, "Dataset ID: %s, Knowledge Base ID: %s, Chat Model ID: %s, Rerank Model ID: %s",
		datasetID, knowledgeBaseID, chatModelID, rerankModelID)

	// Get tenant ID from context for multi-tenancy support
	tenantID := types.MustTenantIDFromContext(ctx)
	logger.Infof(ctx, "Tenant ID: %d", tenantID)

	// Set default values for optional parameters
	if datasetID == "" {
		datasetID = "default"
		logger.Info(ctx, "Using default dataset")
	}

	if rerankModelID == "" {
		// 获取默认的重排模型
		models, err := e.modelService.ListModels(ctx)
		if err == nil {
			if model := types.PickDefaultModel(models, types.ModelTypeRerank); model != nil {
				rerankModelID = model.ID
			}
		}
		if rerankModelID == "" {
			logger.Warnf(ctx, "No rerank model found, skipping rerank")
		} else {
			logger.Infof(ctx, "Using default rerank model: %s", rerankModelID)
		}
	}

	if chatModelID == "" {
		// 获取默认的LLM模型
		models, err := e.modelService.ListModels(ctx)
		if err == nil {
			if model := types.PickChatModel(models, ""); model != nil {
				chatModelID = model.ID
			}
		}
		if chatModelID == "" {
			return nil, fmt.Errorf("no default chat model found")
		}
		logger.Infof(ctx, "Using default chat model: %s", chatModelID)
	}

	judgeModelID := strings.TrimSpace(os.Getenv("WEKNORA_EVALUATION_JUDGE_MODEL_ID"))
	if judgeModelID != "" {
		if judgeModelID == chatModelID {
			return nil, fmt.Errorf("evaluation judge must be separate from the answer model")
		}
		if _, err := e.modelService.GetChatModel(ctx, judgeModelID); err != nil {
			return nil, fmt.Errorf("resolve evaluation judge: %w", err)
		}
	}

	// Handle knowledge base creation if not provided
	if knowledgeBaseID == "" {
		logger.Info(ctx, "No knowledge base ID provided, creating new knowledge base")
		// Create new knowledge base with default evaluation settings
		// 获取默认的嵌入模型和LLM模型
		models, err := e.modelService.ListModels(ctx)
		if err != nil {
			logger.Errorf(ctx, "Failed to list models: %v", err)
			return nil, err
		}

		embeddingModel := types.PickDefaultModel(models, types.ModelTypeEmbedding)
		llmModel := types.PickChatModel(models, "")
		if embeddingModel == nil || llmModel == nil {
			return nil, fmt.Errorf("no default models found for evaluation")
		}
		embeddingModelID, llmModelID := embeddingModel.ID, llmModel.ID

		kb, err := e.knowledgeBaseService.CreateKnowledgeBase(ctx, &types.KnowledgeBase{
			Name:             "evaluation",
			Description:      "evaluation",
			EmbeddingModelID: embeddingModelID,
			SummaryModelID:   llmModelID,
		})
		if err != nil {
			logger.Errorf(ctx, "Failed to create knowledge base: %v", err)
			return nil, err
		}
		knowledgeBaseID = kb.ID
		logger.Infof(ctx, "Created new knowledge base with ID: %s", knowledgeBaseID)
	} else {
		logger.Infof(ctx, "Using existing knowledge base ID: %s", knowledgeBaseID)
		// Create evaluation-specific knowledge base based on existing one
		kb, err := e.knowledgeBaseService.GetKnowledgeBaseByID(ctx, knowledgeBaseID)
		if err != nil {
			logger.Errorf(ctx, "Failed to get knowledge base: %v", err)
			return nil, err
		}

		kb, err = e.knowledgeBaseService.CreateKnowledgeBase(ctx, &types.KnowledgeBase{
			Name:             "evaluation",
			Description:      "evaluation",
			EmbeddingModelID: kb.EmbeddingModelID,
			SummaryModelID:   kb.SummaryModelID,
		})
		if err != nil {
			logger.Errorf(ctx, "Failed to create knowledge base: %v", err)
			return nil, err
		}
		knowledgeBaseID = kb.ID
		logger.Infof(ctx, "Created new knowledge base with ID: %s based on existing one", knowledgeBaseID)
	}

	// Create evaluation task with unique ID
	logger.Info(ctx, "Creating evaluation task")
	taskID := utils.GenerateTaskID("evaluation", tenantID, datasetID)
	logger.Infof(ctx, "Generated task ID: %s", taskID)

	// Prepare evaluation detail with all parameters
	detail := &types.EvaluationDetail{
		Task: &types.EvaluationTask{
			ID:           taskID,
			TenantID:     tenantID,
			DatasetID:    datasetID,
			JudgeModelID: judgeModelID,
			Status:       types.EvaluationStatuePending,
			StartTime:    time.Now(),
		},
		Params: &types.ChatManage{
			PipelineRequest: types.PipelineRequest{
				VectorThreshold:  e.config.Conversation.VectorThreshold,
				KeywordThreshold: e.config.Conversation.KeywordThreshold,
				EmbeddingTopK:    e.config.Conversation.EmbeddingTopK,
				MaxRounds:        e.config.Conversation.MaxRounds,
				RerankModelID:    rerankModelID,
				RerankTopK:       e.config.Conversation.RerankTopK,
				RerankThreshold:  e.config.Conversation.RerankThreshold,
				ChatModelID:      chatModelID,
				SummaryConfig: types.SummaryConfig{
					MaxTokens:           e.config.Conversation.Summary.MaxTokens,
					RepeatPenalty:       e.config.Conversation.Summary.RepeatPenalty,
					TopK:                e.config.Conversation.Summary.TopK,
					TopP:                e.config.Conversation.Summary.TopP,
					Prompt:              e.config.Conversation.Summary.Prompt,
					ContextTemplate:     e.config.Conversation.Summary.ContextTemplate,
					FrequencyPenalty:    e.config.Conversation.Summary.FrequencyPenalty,
					PresencePenalty:     e.config.Conversation.Summary.PresencePenalty,
					NoMatchPrefix:       e.config.Conversation.Summary.NoMatchPrefix,
					Temperature:         e.config.Conversation.Summary.Temperature,
					Seed:                e.config.Conversation.Summary.Seed,
					MaxCompletionTokens: e.config.Conversation.Summary.MaxCompletionTokens,
				},
				FallbackResponse:    e.config.Conversation.FallbackResponse,
				RewritePromptSystem: e.config.Conversation.RewritePromptSystem,
				RewritePromptUser:   e.config.Conversation.RewritePromptUser,
			},
		},
	}

	// Store evaluation task in memory storage
	logger.Info(ctx, "Registering evaluation task")
	if err := createEvaluationRecord(ctx, e.evaluationMemoryStorage.db, detail); err != nil {
		if cleanupErr := e.knowledgeBaseService.DeleteKnowledgeBase(ctx, knowledgeBaseID); cleanupErr != nil {
			logger.Errorf(ctx, "Failed to clean up evaluation knowledge base: %v", cleanupErr)
		}
		return nil, err
	}
	e.evaluationMemoryStorage.register(detail)

	// Start evaluation in background goroutine
	logger.Info(ctx, "Starting evaluation in background")
	go func() {
		// Create new context with logger for background task
		newCtx := logger.CloneContext(ctx)
		logger.Infof(newCtx, "Background evaluation started for task ID: %s", taskID)

		if err := e.evaluationMemoryStorage.update(taskID, func(state *types.EvaluationDetail) {
			state.Task.Status = types.EvaluationStatueRunning
		}); err != nil {
			logger.Errorf(newCtx, "Failed to persist evaluation start: %v", err)
			if cleanupErr := e.knowledgeBaseService.DeleteKnowledgeBase(newCtx, knowledgeBaseID); cleanupErr != nil {
				logger.Errorf(newCtx, "Failed to clean up evaluation knowledge base: %v", cleanupErr)
			}
			return
		}
		err := e.EvalDataset(newCtx, detail, knowledgeBaseID)
		if saveErr := e.evaluationMemoryStorage.update(taskID, func(state *types.EvaluationDetail) {
			if err != nil {
				state.Task.Status = types.EvaluationStatueFailed
				state.Task.ErrMsg = err.Error()
			} else {
				state.Task.Status = types.EvaluationStatueSuccess
				gateConfig := gateways.DefaultQualityGateConfig()
				// Lexical overlap diagnostics are surfaced separately and do not govern release.
				gateConfig.MinAnswerSimilarity, gateConfig.MinAnswerCorrectness = 0, 0
				gate := gateways.NewQualityGate(gateConfig, nil).Evaluate(newCtx, state.Metric)
				state.Quality = &types.EvaluationQualityDecision{Passed: gate.Passed, Issues: gate.Issues}
			}
		}); saveErr != nil {
			logger.Errorf(newCtx, "Failed to persist evaluation completion: %v", saveErr)
		}
		e.evaluationMemoryStorage.remove(taskID)
	}()

	logger.Infof(ctx, "Evaluation task created successfully, task ID: %s", taskID)
	return detail, nil
}

// EvalDataset performs the actual evaluation of a dataset
// Processes each QA pair in parallel and records metrics
func (e *EvaluationService) EvalDataset(ctx context.Context, detail *types.EvaluationDetail, knowledgeBaseID string) error {
	logger.Info(ctx, "Start evaluating dataset")
	logger.Infof(ctx, "Task ID: %s, Dataset ID: %s", detail.Task.ID, detail.Task.DatasetID)

	var knowledge *types.Knowledge
	// The KB already exists, and a failed synchronous call can still return its
	// partially created knowledge. Register cleanup before checking the error.
	defer func() {
		if knowledge != nil {
			logger.Infof(ctx, "Cleaning up resources - deleting knowledge: %s", knowledge.ID)
			if err := deleteReferencedKnowledge(ctx,
				e.knowledgeService,
				knowledgeBaseID,
				[]string{knowledge.ID}); err != nil {
				logger.Errorf(ctx, "Failed to delete knowledge: %v, knowledge ID: %s", err, knowledge.ID)
			}
		}

		logger.Infof(ctx, "Cleaning up resources - deleting knowledge base: %s", knowledgeBaseID)
		if err := e.knowledgeBaseService.DeleteKnowledgeBase(ctx, knowledgeBaseID); err != nil {
			logger.Errorf(
				ctx,
				"Failed to delete knowledge base: %v, knowledge base ID: %s",
				err, knowledgeBaseID,
			)
		}
	}()
	// Retrieve dataset from storage
	dataset, passages, err := e.loadEvaluationInput(ctx, detail.Task.DatasetID)
	if err != nil {
		logger.Errorf(ctx, "Failed to get dataset: %v", err)
		return err
	}
	logger.Infof(ctx, "Dataset retrieved successfully with %d QA pairs", len(dataset))

	// Update total QA pairs count in task details
	if err := e.evaluationMemoryStorage.update(detail.Task.ID, func(params *types.EvaluationDetail) {
		params.Task.Total = len(dataset)
		logger.Infof(ctx, "Updated task total to %d QA pairs", params.Task.Total)
	}); err != nil {
		return err
	}

	logger.Infof(ctx, "Creating knowledge from %d passages", len(passages))

	// Create knowledge base from passages (sync: wait for indexing to complete before querying)
	knowledge, err = e.knowledgeService.CreateKnowledgeFromPassageSync(ctx, knowledgeBaseID, passages, "")
	if err != nil {
		logger.Errorf(ctx, "Failed to create knowledge from passages: %v", err)
		return err
	}
	logger.Infof(ctx, "Knowledge created and indexed successfully, ID: %s", knowledge.ID)

	var judge chat.Chat
	if detail.Task.JudgeModelID != "" {
		judge, err = e.modelService.GetChatModel(ctx, detail.Task.JudgeModelID)
		if err != nil {
			return fmt.Errorf("resolve evaluation judge: %w", err)
		}
	}

	// Initialize parallel evaluation metrics
	var finished int
	var mu sync.Mutex
	var g errgroup.Group
	metricHook := NewHookMetric(len(dataset))
	metricHook.knowledgeID = knowledge.ID

	// Set worker limit based on available CPUs
	g.SetLimit(max(runtime.GOMAXPROCS(0)-1, 1))
	logger.Infof(ctx, "Starting evaluation with %d parallel workers", max(runtime.GOMAXPROCS(0)-1, 1))

	// Process each QA pair in parallel
	for i, qaPair := range dataset {
		qaPair := qaPair
		i := i
		g.Go(func() (runErr error) {
			logger.Infof(ctx, "Processing QA pair %d", i)

			// Prepare chat management parameters for this QA pair
			chatManage := detail.Params.Clone()
			if detail.Task.DatasetID != "default" && e.evaluationMemoryStorage.db != nil {
				sample := &types.EvaluationSample{
					Index: i, Question: qaPair.Question, Reference: qaPair.Answer,
					ReferencePassages: qaPair.PIDs, ExpectedAbstain: len(qaPair.PIDs) == 0,
					FailureStage: "question_answering",
				}
				chatManage.EvaluationSample = sample
				defer func() {
					sample.RecallRanks = evaluationRanks(chatManage.SearchResult, knowledge.ID)
					sample.RerankedRanks = evaluationRanks(chatManage.RerankResult, knowledge.ID)
					if chatManage.ChatResponse != nil {
						sample.Answer = chatManage.ChatResponse.Content
					}
					mu.Lock()
					defer mu.Unlock()
					runErr = errors.Join(runErr, saveEvaluationSample(ctx, e.evaluationMemoryStorage.db, detail.Task, sample))
				}()
			}
			chatManage.Query = qaPair.Question
			chatManage.RewriteQuery = qaPair.Question
			// Set knowledge base ID and search targets for this evaluation
			chatManage.KnowledgeBaseIDs = []string{knowledgeBaseID}
			chatManage.SearchTargets = types.SearchTargets{
				&types.SearchTarget{
					Type:            types.SearchTargetTypeKnowledgeBase,
					KnowledgeBaseID: knowledgeBaseID,
				},
			}

			// Execute knowledge QA pipeline
			logger.Infof(ctx, "Running knowledge QA for question %d", i)
			err := e.sessionService.KnowledgeQAByEvent(ctx, chatManage, types.Pipline["rag"])
			if err != nil {
				logger.Errorf(ctx, "Failed to process question %d: %v", i, err)
				return err
			}

			// Record evaluation metrics
			logger.Infof(ctx, "Recording metrics for QA pair %d", i)
			metricHook.recordInit(i)
			metricHook.recordQaPair(i, qaPair)
			metricHook.recordSearchResult(i, chatManage.SearchResult)
			metricHook.recordRerankResult(i, chatManage.RerankResult)
			metricHook.recordChatResponse(i, chatManage.ChatResponse)
			answer := ""
			if chatManage.ChatResponse != nil {
				answer = chatManage.ChatResponse.Content
			}
			if sample := chatManage.EvaluationSample; sample != nil {
				sample.FailureStage = "independent_judge"
			}
			faithfulness, err := judgeGeneratedAnswer(ctx, judge, qaPair.Question, answer, chatManage)
			if err != nil {
				return fmt.Errorf("question %d: %w", i, err)
			}
			if judge != nil {
				score := 0.0
				switch {
				case len(qaPair.PIDs) == 0 && faithfulness == nil && strings.TrimSpace(answer) != "":
					score = 1
				case len(qaPair.PIDs) > 0 && faithfulness != nil:
					score = *faithfulness
				}
				faithfulness = &score
			}
			if sample := chatManage.EvaluationSample; sample != nil {
				sample.FailureStage = ""
				sample.IndependentScore = faithfulness
			}
			metricHook.recordFinish(i, faithfulness)

			// Update progress metrics
			mu.Lock()
			finished += 1
			metricResult := metricHook.MetricResult()
			defer mu.Unlock()
			return e.evaluationMemoryStorage.update(detail.Task.ID, func(params *types.EvaluationDetail) {
				params.Metric = metricResult
				params.Task.Finished = finished
				logger.Infof(ctx, "Updated task progress: %d/%d completed", finished, params.Task.Total)
			})
		})
	}

	// Wait for all parallel evaluations to complete
	logger.Info(ctx, "Waiting for all evaluation tasks to complete")
	if err := g.Wait(); err != nil {
		logger.Errorf(ctx, "Evaluation error: %v", err)
		return err
	}

	// Final update of evaluation metrics
	return e.evaluationMemoryStorage.update(detail.Task.ID, func(params *types.EvaluationDetail) {
		params.Metric = metricHook.MetricResult()
		params.Task.Finished = finished
	})
}

// getPassageList extracts and organizes passages from QA pairs
// Returns a slice of passages indexed by their passage IDs
func getPassageList(dataset []*types.QAPair) []string {
	pIDMap := make(map[int]string)
	maxPID := 0
	for _, qaPair := range dataset {
		for i := 0; i < len(qaPair.PIDs); i++ {
			pIDMap[qaPair.PIDs[i]] = qaPair.Passages[i]
			maxPID = max(maxPID, qaPair.PIDs[i])
		}
	}
	passages := make([]string, maxPID+1)
	for i := 0; i <= maxPID; i++ {
		if _, ok := pIDMap[i]; ok {
			passages[i] = pIDMap[i]
		}
	}
	return passages
}

// judgeGeneratedAnswer uses the request-local evidence actually sent to the
// generator, never the earlier rendered context or document descriptions.
func judgeGeneratedAnswer(ctx context.Context, judge chat.Chat, question, answer string, manage *types.ChatManage) (*float64, error) {
	if judge != nil && strings.TrimSpace(answer) != "" && (manage == nil || strings.TrimSpace(manage.GenerationEvidence) == "") {
		return nil, errors.New("generation evidence snapshot unavailable for independent judgement")
	}
	evidence := ""
	if manage != nil {
		evidence = manage.GenerationEvidence
	}
	return evaluation.JudgeFaithfulness(ctx, judge, question, answer, evidence)
}
