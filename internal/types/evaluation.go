package types

import (
	"encoding/json"
	"time"
)

// EvaluationStatue represents the status of an evaluation task
type EvaluationStatue int

const (
	EvaluationStatuePending EvaluationStatue = iota // Task is waiting to start
	EvaluationStatueRunning                         // Task is in progress
	EvaluationStatueSuccess                         // Task completed successfully
	EvaluationStatueFailed                          // Task failed
)

// EvaluationTask contains information about an evaluation task
type EvaluationTask struct {
	ID        string `json:"id"`         // Unique task ID
	TenantID  uint64 `json:"tenant_id"`  // Tenant/Organization ID
	DatasetID string `json:"dataset_id"` // Dataset ID for evaluation

	JudgeModelID string           `json:"judge_model_id,omitempty"`
	StartTime    time.Time        `json:"start_time"`        // Task start time
	Status       EvaluationStatue `json:"status"`            // Current task status
	ErrMsg       string           `json:"err_msg,omitempty"` // Error message if failed

	Total    int `json:"total,omitempty"`    // Total items to evaluate
	Finished int `json:"finished,omitempty"` // Completed items count
}

// EvaluationDetail contains detailed evaluation information
type EvaluationDetail struct {
	Quality *EvaluationQualityDecision `json:"quality,omitempty"`
	Task    *EvaluationTask            `json:"task"`             // Evaluation task info
	Params  *ChatManage                `json:"params"`           // Evaluation parameters
	Metric  *MetricResult              `json:"metric,omitempty"` // Evaluation metrics
}

// EvaluationEvidence is the text and source identity of a passage used by a model.
type EvaluationEvidence struct {
	ChunkID        string         `json:"chunk_id"`
	KnowledgeID    string         `json:"knowledge_id"`
	PassageID      int            `json:"passage_id"`
	Text           string         `json:"text"`
	SourceLocators SourceLocators `json:"source_locators,omitempty"`
}

// EvaluationSample records one QA turn for offline replay and scoring.
type EvaluationSample struct {
	Index             int                  `json:"index"`
	Question          string               `json:"question"`
	Reference         string               `json:"reference"`
	ReferencePassages []int                `json:"reference_passage_ids"`
	ExpectedAbstain   bool                 `json:"expected_abstain"`
	Answer            string               `json:"answer"`
	Evidence          []EvaluationEvidence `json:"evidence"`
	RecallRanks       []*int               `json:"recall_ranks"`
	RerankedRanks     []*int               `json:"reranked_ranks"`
	RerankQuery       string               `json:"rerank_query,omitempty"`
	RerankInputs      []EvaluationEvidence `json:"rerank_inputs,omitempty"`
	IndependentScore  *float64             `json:"independent_score,omitempty"`
	FailureStage      string               `json:"failure_stage,omitempty"`
}

// EvaluationSummary is the tenant's history row. Runtime prompt parameters are not returned.
type EvaluationSummary struct {
	Quality *EvaluationQualityDecision `json:"quality,omitempty"`
	Task    *EvaluationTask            `json:"task"`
	Metric  *MetricResult              `json:"metric,omitempty"`
}

// EvaluationQualityDecision reports the fixed offline release thresholds.
type EvaluationQualityDecision struct {
	Passed bool     `json:"passed"`
	Issues []string `json:"issues,omitempty"`
}

// String returns JSON representation of EvaluationTask
func (e *EvaluationTask) String() string {
	b, _ := json.Marshal(e)
	return string(b)
}

// MetricInput contains input data for metric calculation
type MetricInput struct {
	RetrievalGT  [][]int // Ground truth for retrieval
	RetrievalIDs []int   // Retrieved IDs

	GeneratedTexts     string   // Generated text for evaluation
	GeneratedGT        string   // Ground truth text for comparison
	JudgedFaithfulness *float64 // Nil when no independent judge evaluated the answer
}

// MetricResult contains evaluation metrics
type MetricResult struct {
	NoAnswer          NoAnswerMetrics   `json:"no_answer"`
	RetrievalMetrics  RetrievalMetrics  `json:"retrieval_metrics"`  // Retrieval performance metrics
	GenerationMetrics GenerationMetrics `json:"generation_metrics"` // Text generation quality metrics
	RAGASMetrics      RAGASMetrics      `json:"ragas_metrics"`      // RAGAS evaluation metrics
}

// NoAnswerMetrics reports independently judged abstention cases.
type NoAnswerMetrics struct {
	Total  int `json:"total"`
	Judged int `json:"judged"`
	Passed int `json:"passed"`
}

// RetrievalMetrics contains metrics for retrieval evaluation
type RetrievalMetrics struct {
	Precision float64 `json:"precision"` // Precision score
	Recall    float64 `json:"recall"`    // Recall score

	NDCG3  float64 `json:"ndcg3"`  // Normalized Discounted Cumulative Gain at 3
	NDCG10 float64 `json:"ndcg10"` // Normalized Discounted Cumulative Gain at 10
	MRR    float64 `json:"mrr"`    // Mean Reciprocal Rank
	MAP    float64 `json:"map"`    // Mean Average Precision
}

// RAGASMetrics contains RAGAS evaluation metrics
type RAGASMetrics struct {
	FaithfulnessSamples int     `json:"faithfulness_samples"`
	Faithfulness        float64 `json:"faithfulness"`        // Factual consistency of answer
	ContextPrecision    float64 `json:"context_precision"`   // Proportion of relevant items in top K
	ContextRecall       float64 `json:"context_recall"`      // Proportion of ground truth items retrieved
	AnswerCorrectness   float64 `json:"answer_correctness"`  // Combined BLEU and semantic similarity
	SemanticSimilarity  float64 `json:"semantic_similarity"` // Jaccard similarity on word tokens
}

// GenerationMetrics contains metrics for text generation evaluation
type GenerationMetrics struct {
	BLEU1 float64 `json:"bleu1"` // BLEU-1 score
	BLEU2 float64 `json:"bleu2"` // BLEU-2 score
	BLEU4 float64 `json:"bleu4"` // BLEU-4 score

	ROUGE1 float64 `json:"rouge1"` // ROUGE-1 score
	ROUGE2 float64 `json:"rouge2"` // ROUGE-2 score
	ROUGEL float64 `json:"rougel"` // ROUGE-L score
}

// QualityGrade represents the quality grade of a result
type QualityGrade int

const (
	QualityGradeCritical QualityGrade = iota // Critical quality - needs immediate attention
	QualityGradeLow                          // Low quality - below acceptable threshold
	QualityGradeMedium                       // Medium quality - acceptable with improvements
	QualityGradeHigh                         // High quality - meets all thresholds
)

// String returns string representation of QualityGrade
func (g QualityGrade) String() string {
	switch g {
	case QualityGradeCritical:
		return "critical"
	case QualityGradeLow:
		return "low"
	case QualityGradeMedium:
		return "medium"
	case QualityGradeHigh:
		return "high"
	default:
		return "unknown"
	}
}

// EvalState represents different stages of evaluation process
type EvalState int

const (
	StateBegin             EvalState = iota // Evaluation started
	StateAfterQaPairs                       // After loading QA pairs
	StateAfterDataset                       // After processing dataset
	StateAfterEmbedding                     // After generating embeddings
	StateAfterVectorSearch                  // After vector search
	StateAfterRerank                        // After reranking
	StateAfterComplete                      // After completion
	StateEnd                                // Evaluation ended
)
