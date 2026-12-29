package rerank

import (
	"fmt"
	"strings"
)

// ScorePolicy declares how the application may use the model's score. A
// probability-shaped number is not necessarily calibrated for answerability.
type ScorePolicy string

const (
	ScorePolicyThreshold   ScorePolicy = "threshold"
	ScorePolicyRankingOnly ScorePolicy = "ranking_only"
)
const ScorePolicyConfigKey = "rerank_score_policy"

func parseScorePolicy(extra map[string]string) (ScorePolicy, error) {
	switch value := strings.ToLower(strings.TrimSpace(extra[ScorePolicyConfigKey])); value {
	case "", string(ScorePolicyThreshold):
		return ScorePolicyThreshold, nil
	case string(ScorePolicyRankingOnly):
		return ScorePolicyRankingOnly, nil
	default:
		return "", fmt.Errorf("invalid %s %q", ScorePolicyConfigKey, value)
	}
}

// ScorePolicyFor keeps legacy admission unless the model explicitly opts in.
// It does not assert that retained evidence is sufficient to answer a question.
func ScorePolicyFor(model Reranker) ScorePolicy {
	if declarer, ok := model.(interface{ RerankScorePolicy() ScorePolicy }); ok {
		if declarer.RerankScorePolicy() == ScorePolicyRankingOnly {
			return ScorePolicyRankingOnly
		}
	}
	return ScorePolicyThreshold
}
func (r *protocolReranker) RerankScorePolicy() ScorePolicy { return r.scorePolicy }
func (d *debugReranker) RerankScorePolicy() ScorePolicy    { return ScorePolicyFor(d.inner) }
func (l *langfuseReranker) RerankScorePolicy() ScorePolicy { return ScorePolicyFor(l.inner) }
