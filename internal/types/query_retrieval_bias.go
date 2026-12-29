package types

import "context"

type QueryRetrievalBias string

const (
	QueryBiasBalanced QueryRetrievalBias = "balanced"
	QueryBiasSemantic QueryRetrievalBias = "semantic"
	QueryBiasKeyword  QueryRetrievalBias = "keyword"
)

func (b QueryRetrievalBias) Valid() bool {
	return b == QueryBiasBalanced || b == QueryBiasSemantic || b == QueryBiasKeyword
}

type QueryBiasDiagnostics struct {
	Status        string             `json:"status"`
	Bias          QueryRetrievalBias `json:"bias"`
	ModelID       string             `json:"model_id,omitempty"`
	VectorWeight  float64            `json:"vector_weight,omitempty"`
	KeywordWeight float64            `json:"keyword_weight,omitempty"`
}

type queryRetrievalBiasKey struct{}

// WithQueryRetrievalBias is request-local. It never changes the tenant's shared
// config, candidate counts, query, thresholds or either retriever's enable flags.
func WithQueryRetrievalBias(ctx context.Context, bias QueryRetrievalBias) context.Context {
	if !bias.Valid() {
		return ctx
	}
	return context.WithValue(ctx, queryRetrievalBiasKey{}, bias)
}

func RRFConfigForQuery(ctx context.Context, base *RetrievalConfig) *RetrievalConfig {
	bias, ok := ctx.Value(queryRetrievalBiasKey{}).(QueryRetrievalBias)
	if !ok || !bias.Valid() || bias == QueryBiasBalanced {
		return base
	}
	v, k := base.GetEffectiveRRFWeights()
	if bias == QueryBiasSemantic {
		v *= 2
	} else {
		k *= 2
	}
	var copy RetrievalConfig
	if base != nil {
		copy = *base
	}
	copy.RRFVectorWeight = v / (v + k)
	copy.RRFKeywordWeight = k / (v + k)
	return &copy
}

func (d *QueryBiasDiagnostics) Clone() *QueryBiasDiagnostics {
	if d == nil {
		return nil
	}
	copy := *d
	return &copy
}
