package chatpipeline

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRAGInputGuardrailModes(t *testing.T) {
	ctx := context.Background()
	t.Setenv("WEKNORA_RAG_GUARDRAILS", "warn")
	require.NoError(t, CheckRAGInput(ctx, "Please contact test@example.com"))
	t.Setenv("WEKNORA_RAG_GUARDRAILS", "block")
	require.ErrorIs(t, CheckRAGInput(ctx, "Please contact test@example.com"), ErrGuardrailInput)
	require.NoError(t, CheckRAGInput(ctx, "Which section authorizes the fee?"))
}

func TestRAGOutputGateWithoutEvidenceFailsClosed(t *testing.T) {
	t.Setenv("WEKNORA_RAG_ENFORCE_QUALITY", "true")
	manage := &types.ChatManage{PipelineRequest: types.PipelineRequest{FallbackResponse: "Evidence unavailable"}}
	reply := &types.ChatResponse{Content: "Unsupported statement."}
	reviewRAGAnswer(context.Background(), nil, manage, reply)
	require.Equal(t, "Evidence unavailable", reply.Content)
}

func TestRAGAnonymizeMasksInputAndOutput(t *testing.T) {
	t.Setenv("WEKNORA_RAG_GUARDRAILS", "anonymize")
	manage := &types.ChatManage{
		PipelineRequest: types.PipelineRequest{Query: "Send to person@example.com"},
		PipelineState:   types.PipelineState{RewriteQuery: "Lookup person@example.com", UserContent: "Send to person@example.com"},
	}
	require.NoError(t, ApplyRAGInputPolicy(t.Context(), manage))
	require.Equal(t, "Send to [REDACTED]", manage.Query)
	require.Equal(t, "Lookup [REDACTED]", manage.RewriteQuery)
	require.Equal(t, "Send to [REDACTED]", manage.UserContent)
	reply := &types.ChatResponse{Content: "Contact person@example.com or 4111 1111 1111 1111."}
	reviewRAGAnswer(t.Context(), nil, manage, reply)
	require.Equal(t, "Contact [REDACTED] or [REDACTED].", reply.Content)
}

func TestRAGHumanReviewOnlyConfirmsPersistedHandoff(t *testing.T) {
	t.Setenv("WEKNORA_RAG_GUARDRAILS", "review")
	manage := &types.ChatManage{}
	manage.Query = "What does the law say about women and older workers?"
	require.NoError(t, ApplyRAGInputPolicy(t.Context(), manage))
	manage.Query = "女性天生低人一等"
	require.ErrorIs(t, ApplyRAGInputPolicy(t.Context(), manage), ErrGuardrailInput)
	var requests []string
	manage.RequestRAGReview = func(_ context.Context, surface, reason, excerpt string) bool {
		require.NotContains(t, excerpt, "person@example.com")
		requests = append(requests, surface+":"+reason)
		return true
	}
	require.ErrorIs(t, ApplyRAGInputPolicy(t.Context(), manage), ErrGuardrailReview)
	reply := &types.ChatResponse{Content: "Women should never be hired. Contact person@example.com."}
	reviewRAGAnswer(t.Context(), nil, manage, reply)
	require.Equal(t, ErrGuardrailReview.Error(), reply.Content)
	require.Equal(t, []string{"input:possible_bias", "output:possible_bias"}, requests)
}

func TestRAGGuardrailsPreserveVerifiedCitationIDs(t *testing.T) {
	t.Setenv("WEKNORA_RAG_GUARDRAILS", "review")
	for _, id := range []string{"12345678-abcd-4abc-9abc-123456789012", "87654321-abcd-4abc-9abc-987654321012"} {
		manage := &types.ChatManage{}
		manage.MergeResult = []*types.SearchResult{{ID: id, KnowledgeBaseID: "12345678-aaaa-4aaa-9aaa-123456789012"}}
		reply := &types.ChatResponse{Content: `The value is 1000 pages. <kb doc="Manual" chunk_id="` + id + `" kb_id="12345678-aaaa-4aaa-9aaa-123456789012" />`}
		before := reply.Content
		reviewRAGAnswer(t.Context(), nil, manage, reply)
		require.Equal(t, before, reply.Content)
		t.Setenv("WEKNORA_RAG_GUARDRAILS", "anonymize")
		reply.Content = "Contact person@example.com. " + before
		reviewRAGAnswer(t.Context(), nil, manage, reply)
		require.Equal(t, "Contact [REDACTED]. "+before, reply.Content)
		// A visible document label is never exempted by its citation wrapper.
		reply.Content = `<kb doc="person@example.com" chunk_id="` + id + `" />`
		reviewRAGAnswer(t.Context(), nil, manage, reply)
		require.NotContains(t, reply.Content, "person@example.com")
		require.Contains(t, reply.Content, id)
		// A fabricated citation cannot bypass detection using an unknown UUID.
		reply.Content = `<kb chunk_id="11111111-abcd-4abc-9abc-111111111111" />`
		reviewRAGAnswer(t.Context(), nil, manage, reply)
		require.NotContains(t, reply.Content, "111111111111")
		t.Setenv("WEKNORA_RAG_GUARDRAILS", "review")
	}
}

func TestRAGReviewSnapshotIncludesExpandedCitationSources(t *testing.T) {
	first := &types.SearchResult{ID: "11111111-abcd-4abc-9abc-111111111111", Content: "Original clause one.", KnowledgeBaseID: "12345678-abcd-4abc-9abc-123456789012"}
	second := &types.SearchResult{ID: "22222222-abcd-4abc-9abc-222222222222", Content: "Original clause two.", KnowledgeBaseID: first.KnowledgeBaseID}
	manage := &types.ChatManage{}
	manage.MergeResult = []*types.SearchResult{{ID: "merged", Content: "Original clause one. Original clause two.", CitationSources: []*types.SearchResult{first, second}, ContentRewritten: true}}
	refs := GroundedAnswerReferences(manage)
	require.Equal(t, []*types.SearchResult{first, second}, refs)
	// The persistable top-level array now survives JSON even though the transient
	// CitationSources field itself is deliberately excluded from SearchResult JSON.
	raw, err := json.Marshal(refs)
	require.NoError(t, err)
	var stored types.References
	require.NoError(t, json.Unmarshal(raw, &stored))
	require.Len(t, stored, 2)
	require.Equal(t, second.ID, stored[1].ID)
	t.Setenv("WEKNORA_RAG_GUARDRAILS", "review")
	reply := &types.ChatResponse{Content: `Two clauses. <kb doc="Manual" chunk_id="` + second.ID + `" kb_id="` + first.KnowledgeBaseID + `" />`}
	before := reply.Content
	reviewRAGAnswer(t.Context(), nil, manage, reply)
	require.Equal(t, before, reply.Content)
}
