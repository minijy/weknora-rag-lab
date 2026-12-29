package reranking

import (
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/types"
	"testing"
)

func descriptorRow(id string, d SourceDescriptor) *types.SearchResult {
	d.CatalogID = "catalog-v1"
	raw, _ := json.Marshal(d)
	return &types.SearchResult{ID: id + "-chunk", KnowledgeID: id, Metadata: map[string]string{SourceDescriptorMetadataKey: string(raw)}}
}
func TestNamedSourcesUseMetadataAndDoNotInferJurisdictionFromLanguage(t *testing.T) {
	rows := []*types.SearchResult{
		descriptorRow("alpha", SourceDescriptor{ScopeAliases: []string{"Northland"}, Topics: []string{"widgets"}}),
		descriptorRow("beta", SourceDescriptor{ScopeAliases: []string{"Southland"}, Identifiers: []string{"2031/42"}}),
	}
	got := ResolveNamedSources("Compare Northland widgets and Southland 2031 No.42", rows)
	if len(got) != 2 || got[0].KnowledgeID != "alpha" || got[1].KnowledgeID != "beta" {
		t.Fatalf("matches: %+v", got)
	}
	got = ResolveNamedSources("A Northland reader asks about Southland widgets", rows)
	if len(got) != 0 {
		t.Fatalf("borrowed a topic from another scope: %+v", got)
	}
	if len(ResolveNamedSources("Translate this into Northland language", rows)) != 0 {
		t.Fatal("language mention treated as source")
	}
	if rows[0].Metadata[SourceDescriptorMetadataKey] == "" {
		t.Fatal("input changed")
	}
}
func TestNamedSourceAmbiguityMissingOrStaleCatalogFallsBack(t *testing.T) {
	a := descriptorRow("a", SourceDescriptor{ScopeAliases: []string{"Region"}, Topics: []string{"widgets"}})
	b := descriptorRow("b", SourceDescriptor{ScopeAliases: []string{"Region"}, Topics: []string{"widgets"}})
	if len(ResolveNamedSources("Region widgets", []*types.SearchResult{a, b})) != 0 {
		t.Fatal("ambiguous topic forced to a source")
	}
	if len(ResolveNamedSources("Region widgets", []*types.SearchResult{a, {ID: "unknown", KnowledgeID: "unknown"}})) != 0 {
		t.Fatal("incomplete metadata forced a match")
	}
	b.Metadata[SourceDescriptorMetadataKey] = `{"catalog_id":"stale","aliases":["Other Book"]}`
	if len(ResolveNamedSources("Region widgets", []*types.SearchResult{a, b})) != 0 {
		t.Fatal("mixed catalog epochs accepted")
	}
	if len(ResolveNamedSources("Other Book", []*types.SearchResult{b})) != 1 {
		t.Fatal("explicit alias not recognized")
	}
	if len(ResolveNamedSources("Other Booklet", []*types.SearchResult{b})) != 0 {
		t.Fatal("partial word match accepted")
	}
}
