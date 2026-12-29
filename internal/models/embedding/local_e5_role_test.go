package embedding

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// The shipped endpoint example must reach the existing production model factory
// and encode query/document roles on the wire without changing source text.
func TestLocalE5ExamplePreservesRetrievalRoles(t *testing.T) {
	u := newUpstream(t)
	raw, err := os.ReadFile("../../../config/examples/local-e5-model.json")
	require.NoError(t, err)
	var row types.Model
	require.NoError(t, json.Unmarshal(raw, &row))
	row.ID = "local-role-test"
	row.Parameters.BaseURL = u.url
	client, err := newRemoteEmbedder(ConfigFromModel(&row, "", ""), nil)
	require.NoError(t, err)
	texts := []string{"Unchanged original question?", "同一份原文"}
	_, err = client.BatchEmbed(context.Background(), texts)
	require.NoError(t, err)
	_, err = client.BatchEmbed(types.WithEmbedQuery(context.Background()), texts)
	require.NoError(t, err)
	require.Len(t, u.requests, 2)
	require.Equal(t, "document", u.requests[0].body["input_type"])
	require.Equal(t, "query", u.requests[1].body["input_type"])
	for _, r := range u.requests {
		require.Equal(t, []any{texts[0], texts[1]}, r.body["input"])
	}
}
