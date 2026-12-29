package service

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestNamedRecallRejectsAmbiguityAndPreservesBudget(t *testing.T) {
	pythonDocs := []*types.Knowledge{{ID: "en", Source: "https://docs.python.org/3/library/string.html"}, {ID: "zh", Source: "https://docs.python.org/zh-cn/3/library/string.html"}}
	require.Empty(t, namedRecallSources("Python string", pythonDocs))
	require.Equal(t, []string{"en"}, namedRecallSources("Python string", pythonDocs[:1]))
	require.Empty(t, namedRecallSources("Python string.templatelib", pythonDocs[:1]))
	docs := []*types.Knowledge{{ID: "a", Title: "Alpha Regulation"}, {ID: "b", Title: "Beta Regulation"}, {ID: "c", Title: "Alpha Regulation Guidance"}}
	require.Equal(t, []string{"b"}, namedRecallSources("Compare 《Alpha Regulation》 and 《Beta Regulation》", docs))
	docs = docs[:2]
	require.Equal(t, []string{"a", "b"}, namedRecallSources("Compare Alpha Regulation and Beta Regulation", docs))
	var a, b, global []*types.IndexWithScore
	for i := 0; i < 30; i++ {
		a = append(a, &types.IndexWithScore{ChunkID: fmt.Sprintf("a%d", i), Score: 0.8})
		b = append(b, &types.IndexWithScore{ChunkID: fmt.Sprintf("b%d", i), Score: 0.4})
	}
	global = append(global, a...)
	global = append(global, b...)
	got := interleaveNamedRecall(global, [][]*types.IndexWithScore{a, b}, 30)
	require.Len(t, got, 30)
	for i := 0; i < 15; i++ {
		require.Same(t, a[i], got[2*i])
		require.Same(t, b[i], got[2*i+1])
	}
	require.Equal(t, 0.8, a[0].Score)
	require.Equal(t, 0.4, b[0].Score)
}

func TestFrozenCatalogNamedRecallResolution(t *testing.T) {
	root := os.Getenv("WEKNORA_ENGINEERING_ROOT")
	if root == "" {
		t.Skip("explicit offline full catalog audit")
	}
	var documents []*types.Knowledge
	paths, err := filepath.Glob(filepath.Join(root, "outputs/real240-gemini35/http-ingestion-evidence/*.json"))
	require.NoError(t, err)
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		require.NoError(t, err)
		var d struct {
			Knowledge *types.Knowledge `json:"knowledge"`
		}
		require.NoError(t, json.Unmarshal(raw, &d))
		documents = append(documents, d.Knowledge)
	}
	var q struct {
		Questions []struct {
			ID    string `json:"id"`
			Query string `json:"question"`
		} `json:"questions"`
	}
	raw, err := os.ReadFile(filepath.Join(root, "outputs/real240-gemini35/questions-freeze.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &q))
	rows := []map[string]any{}
	for _, c := range q.Questions {
		rows = append(rows, map[string]any{"id": c.ID, "sources": namedRecallSources(c.Query, documents)})
	}
	raw, err = json.MarshalIndent(rows, "", "  ")
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "outputs/engineering-completion/catalog-resolution.json"), raw, 0600))
}
