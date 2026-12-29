package service

import (
	"context"
	"sync"

	"github.com/Tencent/WeKnora/internal/application/service/metric"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// MetricList stores and aggregates metric results
type MetricList struct {
	results []*types.MetricResult
}

// metricCalculators defines all metrics to be calculated
var metricCalculators = []struct {
	calc     interfaces.Metrics                 // Metric calculator implementation
	getField func(*types.MetricResult) *float64 // Field accessor for result
}{
	// Retrieval Metrics
	{metric.NewPrecisionMetric(), func(r *types.MetricResult) *float64 { return &r.RetrievalMetrics.Precision }},
	{metric.NewRecallMetric(), func(r *types.MetricResult) *float64 { return &r.RetrievalMetrics.Recall }},
	{metric.NewNDCGMetric(3), func(r *types.MetricResult) *float64 { return &r.RetrievalMetrics.NDCG3 }},
	{metric.NewNDCGMetric(10), func(r *types.MetricResult) *float64 { return &r.RetrievalMetrics.NDCG10 }},
	{metric.NewMRRMetric(), func(r *types.MetricResult) *float64 { return &r.RetrievalMetrics.MRR }},
	{metric.NewMAPMetric(), func(r *types.MetricResult) *float64 { return &r.RetrievalMetrics.MAP }},

	// Generation Metrics
	{metric.NewBLEUMetric(true, metric.BLEU1Gram), func(r *types.MetricResult) *float64 {
		return &r.GenerationMetrics.BLEU1
	}},
	{metric.NewBLEUMetric(true, metric.BLEU2Gram), func(r *types.MetricResult) *float64 {
		return &r.GenerationMetrics.BLEU2
	}},
	{metric.NewBLEUMetric(true, metric.BLEU4Gram), func(r *types.MetricResult) *float64 {
		return &r.GenerationMetrics.BLEU4
	}},
	{metric.NewRougeMetric(true, "rouge-1", "f"), func(r *types.MetricResult) *float64 {
		return &r.GenerationMetrics.ROUGE1
	}},
	{metric.NewRougeMetric(true, "rouge-2", "f"), func(r *types.MetricResult) *float64 {
		return &r.GenerationMetrics.ROUGE2
	}},
	{metric.NewRougeMetric(true, "rouge-l", "f"), func(r *types.MetricResult) *float64 {
		return &r.GenerationMetrics.ROUGEL
	}},

	// RAGAS Metrics
	{metric.NewContextPrecisionMetric(10), func(r *types.MetricResult) *float64 {
		return &r.RAGASMetrics.ContextPrecision
	}},
	{metric.NewContextRecallMetric(), func(r *types.MetricResult) *float64 {
		return &r.RAGASMetrics.ContextRecall
	}},
	{metric.NewAnswerSemanticSimilarityMetric(), func(r *types.MetricResult) *float64 {
		return &r.RAGASMetrics.SemanticSimilarity
	}},
	{metric.NewAnswerCorrectnessMetric(), func(r *types.MetricResult) *float64 {
		return &r.RAGASMetrics.AnswerCorrectness
	}},
}

// Append calculates and stores metrics for given input
func (m *MetricList) Append(metricInput *types.MetricInput) {
	result := &types.MetricResult{}
	// Calculate all configured metrics
	for _, c := range metricCalculators {
		score := c.calc.Compute(metricInput)
		*c.getField(result) = score
	}
	if len(metricInput.RetrievalGT) == 0 || len(metricInput.RetrievalGT[0]) == 0 {
		result.NoAnswer.Total = 1
		if metricInput.JudgedFaithfulness != nil {
			result.NoAnswer.Judged = 1
			if *metricInput.JudgedFaithfulness == 1 {
				result.NoAnswer.Passed = 1
			}
		}
	} else if metricInput.JudgedFaithfulness != nil {
		result.RAGASMetrics.Faithfulness = *metricInput.JudgedFaithfulness
		result.RAGASMetrics.FaithfulnessSamples = 1
	}
	logger.Infof(context.Background(), "metric: %v", result)
	m.results = append(m.results, result)
}

// Avg calculates average of all stored metric results
func (m *MetricList) Avg() *types.MetricResult {
	if len(m.results) == 0 {
		return &types.MetricResult{}
	}

	avgResult := &types.MetricResult{}

	// Calculate average for each metric
	for _, config := range metricCalculators {
		sum := 0.0
		count := 0
		retrieval := false
		switch config.calc.(type) {
		case *metric.PrecisionMetric, *metric.RecallMetric, *metric.NDCGMetric,
			*metric.MRRMetric, *metric.MAPMetric, *metric.ContextPrecisionMetric, *metric.ContextRecallMetric:
			retrieval = true
		}
		for _, r := range m.results {
			if !retrieval || r.NoAnswer.Total == 0 {
				sum += *config.getField(r)
				count++
			}
		}
		if count > 0 {
			*config.getField(avgResult) = sum / float64(count)
		}
	}
	for _, result := range m.results {
		avgResult.NoAnswer.Total += result.NoAnswer.Total
		avgResult.NoAnswer.Judged += result.NoAnswer.Judged
		avgResult.NoAnswer.Passed += result.NoAnswer.Passed
		avgResult.RAGASMetrics.Faithfulness += result.RAGASMetrics.Faithfulness
		avgResult.RAGASMetrics.FaithfulnessSamples += result.RAGASMetrics.FaithfulnessSamples
	}
	if avgResult.RAGASMetrics.FaithfulnessSamples > 0 {
		avgResult.RAGASMetrics.Faithfulness /= float64(avgResult.RAGASMetrics.FaithfulnessSamples)
	}
	return avgResult
}

// HookMetric tracks evaluation metrics for QA pairs
type HookMetric struct {
	knowledgeID      string          // Identity of the indexed evaluation corpus
	qaPairMetricList []*qaPairMetric // Per-QA pair metrics
	metricResults    *MetricList     // Aggregated results
	mu               *sync.RWMutex   // Thread safety
}

// qaPairMetric stores metrics for a single QA pair
type qaPairMetric struct {
	qaPair       *types.QAPair
	searchResult []*types.SearchResult
	rerankResult []*types.SearchResult
	chatResponse *types.ChatResponse
}

// NewHookMetric creates a new HookMetric with given capacity
func NewHookMetric(capacity int) *HookMetric {
	return &HookMetric{
		metricResults:    &MetricList{},
		qaPairMetricList: make([]*qaPairMetric, capacity),
		mu:               &sync.RWMutex{},
	}
}

// recordInit initializes metric tracking for a QA pair
func (h *HookMetric) recordInit(index int) {
	h.qaPairMetricList[index] = &qaPairMetric{}
}

// recordQaPair records the QA pair data
func (h *HookMetric) recordQaPair(index int, qaPair *types.QAPair) {
	h.qaPairMetricList[index].qaPair = qaPair
}

// recordSearchResult records search results
func (h *HookMetric) recordSearchResult(index int, searchResult []*types.SearchResult) {
	h.qaPairMetricList[index].searchResult = searchResult
}

// recordRerankResult records reranked results
func (h *HookMetric) recordRerankResult(index int, rerankResult []*types.SearchResult) {
	h.qaPairMetricList[index].rerankResult = rerankResult
}

// recordChatResponse records the generated chat response
func (h *HookMetric) recordChatResponse(index int, chatResponse *types.ChatResponse) {
	h.qaPairMetricList[index].chatResponse = chatResponse
}

// recordFinish finalizes metrics for a QA pair
func (h *HookMetric) recordFinish(index int, faithfulness *float64) {
	// Prepare retrieval source: prefer rerank results, fall back to search results
	retrievalSource := h.qaPairMetricList[index].rerankResult
	if len(retrievalSource) == 0 {
		retrievalSource = h.qaPairMetricList[index].searchResult
	}

	qaPair := h.qaPairMetricList[index].qaPair
	retrievalIDs := rankedPassageIDs(qaPair.PIDs, h.knowledgeID, retrievalSource)
	// Get generated text if available
	generatedTexts := ""
	if h.qaPairMetricList[index].chatResponse != nil {
		generatedTexts = h.qaPairMetricList[index].chatResponse.Content
	}

	// Prepare metric input data
	metricInput := &types.MetricInput{
		RetrievalGT:        [][]int{qaPair.PIDs},
		RetrievalIDs:       retrievalIDs,
		GeneratedTexts:     generatedTexts,
		GeneratedGT:        qaPair.Answer,
		JudgedFaithfulness: faithfulness,
	}

	// Thread-safe append of metrics
	h.mu.Lock()
	defer h.mu.Unlock()
	h.metricResults.Append(metricInput)
}

// rankedPassageIDs preserves every candidate position. Unmatched passages receive
// an ID outside the question's gold set, so they still count against precision.
func rankedPassageIDs(goldIDs []int, knowledgeID string, ranked []*types.SearchResult) []int {
	gold := make(map[int]bool, len(goldIDs))
	for _, id := range goldIDs {
		gold[id] = true
	}
	unmatched := -1
	for gold[unmatched] {
		unmatched--
	}
	ids := make([]int, 0, len(ranked))
	for _, candidate := range ranked {
		id := unmatched
		if candidate != nil && candidate.KnowledgeID == knowledgeID && gold[candidate.ChunkIndex] {
			id = candidate.ChunkIndex
		}
		ids = append(ids, id)
	}
	return ids
}

// MetricResult returns the averaged metric results
func (h *HookMetric) MetricResult() *types.MetricResult {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.metricResults.Avg()
}
