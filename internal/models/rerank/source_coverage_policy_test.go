package rerank

import "testing"

func TestNamedSourcePolicyIsExplicitAndSurvivesDecorators(t *testing.T) {
	for _, tc := range []struct {
		raw          string
		enabled, bad bool
	}{{"", false, false}, {"none", false, false}, {"named_sources", true, false}, {"auto", false, true}} {
		enabled, err := sourceCoverageConfigured(map[string]string{SourceCoverageConfigKey: tc.raw})
		if enabled != tc.enabled || (err != nil) != tc.bad {
			t.Fatalf("%q: %v %v", tc.raw, enabled, err)
		}
	}
	if NamedSourceCoverageFor(nil) {
		t.Fatal("undeclared models changed")
	}
	withRerankSSRFWhitelist(t, "127.0.0.1")
	for _, enabled := range []bool{false, true} {
		policy := "none"
		if enabled {
			policy = "named_sources"
		}
		model, err := NewReranker(&RerankerConfig{ModelID: "test", BaseURL: "http://127.0.0.1:18442/v1", Provider: "openai", ExtraConfig: map[string]string{SourceCoverageConfigKey: policy}})
		if err != nil {
			t.Fatal(err)
		}
		wrapped := &langfuseReranker{inner: &debugReranker{inner: model}}
		if NamedSourceCoverageFor(wrapped) != enabled {
			t.Fatal("declaration lost")
		}
	}
}
