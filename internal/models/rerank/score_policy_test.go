package rerank

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	modelruntime "github.com/Tencent/WeKnora/internal/models/runtime"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestScorePolicyRequiresExplicitValidDeclaration(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want ScorePolicy
		bad  bool
	}{{"", ScorePolicyThreshold, false}, {"threshold", ScorePolicyThreshold, false}, {"ranking_only", ScorePolicyRankingOnly, false}, {" ranking_ONLY ", ScorePolicyRankingOnly, false}, {"0.01", "", true}, {"auto", "", true}} {
		got, err := parseScorePolicy(map[string]string{ScorePolicyConfigKey: tc.raw})
		if (err != nil) != tc.bad || got != tc.want {
			t.Fatalf("%q got %q %v", tc.raw, got, err)
		}
	}
	if ScorePolicyFor(nil) != ScorePolicyThreshold {
		t.Fatal("unknown models must keep threshold admission")
	}
}
func TestScorePolicyFactoryAndDecoratorsPreserveDeclaration(t *testing.T) {
	withRerankSSRFWhitelist(t, "127.0.0.1")
	for _, policy := range []ScorePolicy{ScorePolicyThreshold, ScorePolicyRankingOnly} {
		row := &types.Model{Name: "test-reranker", Source: types.ModelSourceRemote, Parameters: types.ModelParameters{Provider: "openai", BaseURL: "http://127.0.0.1:18442/v1", ExtraConfig: map[string]string{ScorePolicyConfigKey: string(policy)}}}
		model, err := NewReranker(ConfigFromModel(row, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		wrapped := &langfuseReranker{inner: &debugReranker{inner: model}}
		if ScorePolicyFor(wrapped) != policy {
			t.Fatal("factory/decorator lost score policy")
		}
	}
	_, err := NewReranker(&RerankerConfig{ExtraConfig: map[string]string{ScorePolicyConfigKey: "arbitrary"}})
	if err == nil {
		t.Fatal("invalid policy accepted")
	}
}

func TestScorePolicyExampleUsesSameHTTPInferenceRequest(t *testing.T) {
	u := newUpstream(t)
	raw, err := os.ReadFile("../../../config/examples/local-bge-ranking-only-model.json")
	if err != nil {
		t.Fatal(err)
	}
	var row types.Model
	if err = json.Unmarshal(raw, &row); err != nil {
		t.Fatal(err)
	}
	row.Parameters.BaseURL = u.url
	if err = modelruntime.ValidateRow(row.Name, row.Type, &row.Parameters); err != nil {
		t.Fatal(err)
	}
	for _, policy := range []ScorePolicy{ScorePolicyThreshold, ScorePolicyRankingOnly} {
		row.Parameters.ExtraConfig[ScorePolicyConfigKey] = string(policy)
		model, err := NewReranker(ConfigFromModel(&row, "", ""))
		if err != nil {
			t.Fatal(err)
		}
		if ScorePolicyFor(model) != policy {
			t.Fatal("profile policy lost")
		}
		results, err := model.Rerank(context.Background(), "original query", []string{"original document"})
		if err != nil {
			t.Fatal(err)
		}
		if len(results) != 1 {
			t.Fatal("score transport changed")
		}
	}
	if len(u.requests) != 2 || !reflect.DeepEqual(u.requests[0].body, u.requests[1].body) {
		t.Fatal("application score policy changed inference request")
	}
	if _, ok := u.requests[1].body[ScorePolicyConfigKey]; ok {
		t.Fatal("local admission policy leaked into provider request")
	}
}
