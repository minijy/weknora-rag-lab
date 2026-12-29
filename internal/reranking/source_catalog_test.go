package reranking

import (
	"github.com/Tencent/WeKnora/internal/types"
	"reflect"
	"slices"
	"testing"
)

func TestSourceCatalogChecksUnretrievedOwnersAndIsDeterministic(t *testing.T) {
	a := &types.Knowledge{ID: "a", Title: "Widget Rules", FileName: "cn-widget-rules.html", Source: "https://agency.gov.cn/rules/2030/42"}
	b := &types.Knowledge{ID: "b", Title: "Widget Rules", FileName: "cn-widget-manual.html", Source: "https://agency.gov.cn/manual"}
	c := BuildSourceCatalog([]*types.Knowledge{a, b})
	if !reflect.DeepEqual(c, BuildSourceCatalog([]*types.Knowledge{b, a})) {
		t.Fatal("catalog depends on query/result order")
	}
	row := descriptorRow("a", c["a"])
	if len(ResolveNamedSources("Widget Rules", []*types.SearchResult{row})) != 0 {
		t.Fatal("unretrieved duplicate alias was treated as unique")
	}
	if slices.Contains(c["a"].Topics, "widget") || slices.Contains(c["b"].Topics, "widget") {
		t.Fatal("shared topic retained")
	}
	if c["a"].CatalogID == BuildSourceCatalog([]*types.Knowledge{a})["a"].CatalogID {
		t.Fatal("catalog changes did not invalidate epoch")
	}
	if len(c["a"].Identifiers) != 1 {
		t.Fatal("URL identifier missing")
	}
}
