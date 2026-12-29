package metric

import "github.com/Tencent/WeKnora/internal/types"

// ContextPrecisionMetric measures the proportion of relevant retrieved items
// among the top retrieved results
type ContextPrecisionMetric struct {
	TopK int
}

// NewContextPrecisionMetric creates a new context precision metric calculator
func NewContextPrecisionMetric(topK int) *ContextPrecisionMetric {
	return &ContextPrecisionMetric{TopK: topK}
}

// Compute calculates context precision@k
// ContextPrecision@k = | Relevant items in top k | / k
func (c *ContextPrecisionMetric) Compute(metricInput *types.MetricInput) float64 {
	if len(metricInput.RetrievalIDs) == 0 {
		return 0.0
	}

	// Get ground truth passage IDs
	gtSet := make(map[int]struct{})
	for _, pids := range metricInput.RetrievalGT {
		for _, pid := range pids {
			gtSet[pid] = struct{}{}
		}
	}

	// Count relevant items in top K
	topK := c.TopK
	if topK > len(metricInput.RetrievalIDs) {
		topK = len(metricInput.RetrievalIDs)
	}

	if topK <= 0 {
		return 0
	}
	relevantCount := Hit(metricInput.RetrievalIDs[:topK], gtSet)

	return float64(relevantCount) / float64(topK)
}

// ContextRecallMetric measures the proportion of ground truth items that were retrieved
type ContextRecallMetric struct{}

// NewContextRecallMetric creates a new context recall metric calculator
func NewContextRecallMetric() *ContextRecallMetric {
	return &ContextRecallMetric{}
}

// Compute calculates context recall
// ContextRecall = | Relevant items in top k | / | Ground truth items |
func (c *ContextRecallMetric) Compute(metricInput *types.MetricInput) float64 {
	if len(metricInput.RetrievalGT) == 0 {
		return 0.0
	}

	// Get ground truth passage IDs
	gtSet := make(map[int]struct{})
	for _, pids := range metricInput.RetrievalGT {
		for _, pid := range pids {
			gtSet[pid] = struct{}{}
		}
	}

	if len(gtSet) == 0 {
		return 0.0
	}

	// Count retrieved items that are in ground truth
	retrievedSet := ToSet(metricInput.RetrievalIDs)
	relevantRetrieved := 0
	for pid := range gtSet {
		if _, ok := retrievedSet[pid]; ok {
			relevantRetrieved++
		}
	}

	return float64(relevantRetrieved) / float64(len(gtSet))
}

// AnswerSemanticSimilarityMetric measures semantic similarity between generated and ground truth answers
// Using simplified Jaccard similarity for words - in production, use embedding-based similarity
type AnswerSemanticSimilarityMetric struct{}

// NewAnswerSemanticSimilarityMetric creates a new semantic similarity metric calculator
func NewAnswerSemanticSimilarityMetric() *AnswerSemanticSimilarityMetric {
	return &AnswerSemanticSimilarityMetric{}
}

// Compute calculates answer semantic similarity
func (a *AnswerSemanticSimilarityMetric) Compute(metricInput *types.MetricInput) float64 {
	if metricInput.GeneratedTexts == "" || metricInput.GeneratedGT == "" {
		return 0.0
	}

	// Simple Jaccard similarity on word tokens
	candidateWords := ToSet(splitIntoWords(splitSentences(metricInput.GeneratedTexts)))
	referenceWords := ToSet(splitIntoWords(splitSentences(metricInput.GeneratedGT)))

	return a.jaccardSimilarity(candidateWords, referenceWords)
}

func (a *AnswerSemanticSimilarityMetric) jaccardSimilarity(set1, set2 map[string]struct{}) float64 {
	if len(set1) == 0 && len(set2) == 0 {
		return 1.0
	}
	if len(set1) == 0 || len(set2) == 0 {
		return 0.0
	}

	intersection := 0
	for k := range set1 {
		if _, ok := set2[k]; ok {
			intersection++
		}
	}

	union := len(set1) + len(set2) - intersection
	if union == 0 {
		return 0.0
	}

	return float64(intersection) / float64(union)
}

// AnswerCorrectnessMetric measures the correctness of the generated answer
// Combining BLEU and semantic similarity
type AnswerCorrectnessMetric struct{}

// NewAnswerCorrectnessMetric creates a new correctness metric calculator
func NewAnswerCorrectnessMetric() *AnswerCorrectnessMetric {
	return &AnswerCorrectnessMetric{}
}

// Compute calculates answer correctness
func (a *AnswerCorrectnessMetric) Compute(metricInput *types.MetricInput) float64 {
	// Calculate BLEU score
	bleu := NewBLEUMetric(true, BLEU4Gram)
	bleuScore := bleu.Compute(metricInput)

	// Calculate semantic similarity
	similarity := NewAnswerSemanticSimilarityMetric()
	similarityScore := similarity.Compute(metricInput)

	// Combined score (weighted average)
	return 0.5*bleuScore + 0.5*similarityScore
}
