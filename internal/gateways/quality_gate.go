package gateways

import (
	"context"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/monitoring"
	"github.com/Tencent/WeKnora/internal/types"
)

// QualityGateConfig configures the quality gate thresholds
type QualityGateConfig struct {
	// Retrieval thresholds
	MinContextPrecision float64 `json:"min_context_precision"`
	MinContextRecall    float64 `json:"min_context_recall"`

	// Generation thresholds
	MinAnswerSimilarity  float64 `json:"min_answer_similarity"`
	MinAnswerCorrectness float64 `json:"min_answer_correctness"`
	MinFaithfulness      float64 `json:"min_faithfulness"`

	// Latency thresholds
	MaxLatency time.Duration `json:"max_latency"`

	// Route to different pipelines based on quality
	HighQualityRoute   string `json:"high_quality_route"`
	MediumQualityRoute string `json:"medium_quality_route"`
	LowQualityRoute    string `json:"low_quality_route"`
}

// DefaultQualityGateConfig returns the default quality gate configuration
func DefaultQualityGateConfig() QualityGateConfig {
	return QualityGateConfig{
		MinContextPrecision:  0.75,
		MinContextRecall:     0.75,
		MinAnswerSimilarity:  0.7,
		MinAnswerCorrectness: 0.6,
		MinFaithfulness:      0.85,
		MaxLatency:           5 * time.Second,
		HighQualityRoute:     "fast",
		MediumQualityRoute:   "balanced",
		LowQualityRoute:      "thorough",
	}
}

// QualityGateResult represents the result of a quality gate evaluation
type QualityGateResult struct {
	Passed     bool                `json:"passed"`
	Score      float64             `json:"score"`
	Grade      types.QualityGrade  `json:"grade"`
	Route      string              `json:"route"`
	Metrics    *types.MetricResult `json:"metrics,omitempty"`
	Thresholds QualityGateConfig   `json:"thresholds"`
	Issues     []string            `json:"issues,omitempty"`
}

// QualityGate evaluates query quality and routes accordingly
type QualityGate struct {
	config  QualityGateConfig
	monitor *monitoring.Monitoring
}

// NewQualityGate creates a new quality gate instance
func NewQualityGate(config QualityGateConfig, monitor *monitoring.Monitoring) *QualityGate {
	if config.MaxLatency == 0 {
		config.MaxLatency = 5 * time.Second
	}
	return &QualityGate{
		config:  config,
		monitor: monitor,
	}
}

// Evaluate evaluates the quality of a query result and returns the gate result
func (q *QualityGate) Evaluate(ctx context.Context, metricResult *types.MetricResult) *QualityGateResult {
	result := &QualityGateResult{
		Thresholds: q.config,
		Issues:     []string{},
	}

	if metricResult == nil {
		result.Passed = false
		result.Grade = types.QualityGradeLow
		result.Route = q.config.LowQualityRoute
		result.Issues = append(result.Issues, "no metric result available")
		return result
	}

	// Calculate score based on metrics
	score := q.calculateScore(metricResult)
	result.Score = score

	// Determine grade
	result.Grade = q.determineGrade(score)

	// Check thresholds and collect issues
	issues := q.checkThresholds(metricResult)
	result.Issues = issues

	// Determine route
	result.Route = q.determineRoute(result.Grade, len(issues) > 0)

	// Set passed based on whether there are critical issues
	result.Passed = len(issues) == 0

	return result
}

// calculateScore calculates an overall quality score from metrics
func (q *QualityGate) calculateScore(metrics *types.MetricResult) float64 {
	score := 0.0
	weightCount := 0

	// Weight for each metric category
	retrievalWeight := 0.3
	generationWeight := 0.3
	ragasWeight := 0.4

	// Retrieval metrics score
	if metrics.RetrievalMetrics.Precision > 0 || metrics.RetrievalMetrics.Recall > 0 {
		retrievalScore := (metrics.RetrievalMetrics.Precision + metrics.RetrievalMetrics.Recall) / 2
		score += retrievalScore * retrievalWeight
		weightCount += 1
	}

	// Generation metrics score (use ROUGE-L as primary indicator)
	if metrics.GenerationMetrics.ROUGEL > 0 {
		score += metrics.GenerationMetrics.ROUGEL * generationWeight
		weightCount += 1
	}

	// RAGAS metrics score
	ragasCount := 0
	ragasTotal := 0.0

	if metrics.RAGASMetrics.FaithfulnessSamples > 0 {
		ragasTotal += metrics.RAGASMetrics.Faithfulness
		ragasCount++
	}
	if metrics.RAGASMetrics.SemanticSimilarity > 0 {
		ragasTotal += metrics.RAGASMetrics.SemanticSimilarity
		ragasCount++
	}
	if metrics.RAGASMetrics.AnswerCorrectness > 0 {
		ragasTotal += metrics.RAGASMetrics.AnswerCorrectness
		ragasCount++
	}

	if ragasCount > 0 {
		ragasScore := ragasTotal / float64(ragasCount)
		score += ragasScore * ragasWeight
		weightCount += 1
	}

	// If no metrics available, return neutral score
	if weightCount == 0 {
		return 0.5
	}

	return score
}

// determineGrade determines the quality grade based on score
func (q *QualityGate) determineGrade(score float64) types.QualityGrade {
	if score >= 0.8 {
		return types.QualityGradeHigh
	} else if score >= 0.6 {
		return types.QualityGradeMedium
	} else if score >= 0.4 {
		return types.QualityGradeLow
	}
	return types.QualityGradeCritical
}

// checkThresholds checks if metrics meet the configured thresholds
func (q *QualityGate) checkThresholds(metrics *types.MetricResult) []string {
	issues := []string{}

	// Check RAGAS thresholds (ContextPrecision/ContextRecall are in RAGASMetrics)
	if metrics.RAGASMetrics.ContextPrecision < q.config.MinContextPrecision {
		issues = append(issues, fmt.Sprintf("context_precision %.3f below threshold %.3f",
			metrics.RAGASMetrics.ContextPrecision, q.config.MinContextPrecision))
	}

	if metrics.RAGASMetrics.ContextRecall < q.config.MinContextRecall {
		issues = append(issues, fmt.Sprintf("context_recall %.3f below threshold %.3f",
			metrics.RAGASMetrics.ContextRecall, q.config.MinContextRecall))
	}

	// Check RAGAS thresholds
	if metrics.RAGASMetrics.FaithfulnessSamples == 0 {
		issues = append(issues, "faithfulness was not independently evaluated")
	} else if metrics.RAGASMetrics.Faithfulness < q.config.MinFaithfulness {
		issues = append(issues, fmt.Sprintf("faithfulness %.3f below threshold %.3f",
			metrics.RAGASMetrics.Faithfulness, q.config.MinFaithfulness))
	}

	if metrics.NoAnswer.Passed < metrics.NoAnswer.Total {
		issues = append(issues, fmt.Sprintf("no-answer cases passed %d of %d (%d judged)",
			metrics.NoAnswer.Passed, metrics.NoAnswer.Total, metrics.NoAnswer.Judged))
	}

	if metrics.RAGASMetrics.SemanticSimilarity < q.config.MinAnswerSimilarity {
		issues = append(issues, fmt.Sprintf("semantic_similarity %.3f below threshold %.3f",
			metrics.RAGASMetrics.SemanticSimilarity, q.config.MinAnswerSimilarity))
	}

	if metrics.RAGASMetrics.AnswerCorrectness < q.config.MinAnswerCorrectness {
		issues = append(issues, fmt.Sprintf("answer_correctness %.3f below threshold %.3f",
			metrics.RAGASMetrics.AnswerCorrectness, q.config.MinAnswerCorrectness))
	}

	return issues
}

// determineRoute determines the pipeline route based on quality
func (q *QualityGate) determineRoute(grade types.QualityGrade, hasIssues bool) string {
	if hasIssues {
		return q.config.LowQualityRoute
	}
	switch grade {
	case types.QualityGradeHigh:
		return q.config.HighQualityRoute
	case types.QualityGradeMedium:
		return q.config.MediumQualityRoute
	default:
		// Low or Critical - use thorough route for better results
		return q.config.LowQualityRoute
	}
}

// RouteQuery routes a query to the appropriate pipeline based on quality evaluation
func (q *QualityGate) RouteQuery(ctx context.Context, query string, metricResult *types.MetricResult) (string, *QualityGateResult) {
	startTime := time.Now()
	defer func() {
		if q.monitor != nil {
			q.monitor.RecordMetric(monitoring.PhaseGuardrails, time.Since(startTime), nil, nil)
		}
	}()

	result := q.Evaluate(ctx, metricResult)
	logger.Debugf(ctx, "quality gate evaluated: grade=%s route=%s score=%.3f",
		result.Grade, result.Route, result.Score)

	return result.Route, result
}

// BatchEvaluate evaluates multiple results and returns aggregated quality gate results
func (q *QualityGate) BatchEvaluate(ctx context.Context, results []*types.MetricResult) []QualityGateResult {
	gateResults := make([]QualityGateResult, len(results))
	for i, result := range results {
		gateResults[i] = *q.Evaluate(ctx, result)
	}
	return gateResults
}
