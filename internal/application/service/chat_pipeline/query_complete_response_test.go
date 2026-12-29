package chatpipeline

import (
	"github.com/Tencent/WeKnora/internal/types"
	"reflect"
	"testing"
)

func TestIncompleteQueryResponseCannotDisableRetrievalOrRewrite(t *testing.T) {
	for _, tc := range []struct {
		name     string
		response *types.ChatResponse
		want     string
	}{
		{"nil", nil, "missing_response"},
		{"empty", &types.ChatResponse{Content: " \n", FinishReason: "stop"}, "empty_response"},
		{"length complete looking JSON", &types.ChatResponse{Content: `{"rewrite_query":"changed","intent":"chitchat"}`, FinishReason: "length"}, "incomplete_response"},
		{"cut JSON", &types.ChatResponse{Content: `{"intent":"chitchat","rewrite_query":"cut`, FinishReason: "stop"}, "invalid_structured_response"},
		{"content filter", &types.ChatResponse{Content: `{"intent":"chitchat"}`, FinishReason: "content_filter"}, "incomplete_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cm := &types.ChatManage{}
			cm.Query = "原问题 original"
			cm.RewriteQuery = cm.Query
			cm.Intent = types.IntentKBSearch
			before := *cm
			p := &PluginQueryUnderstand{}
			if got := p.applyCompleteQueryResponse(cm, tc.response); got != tc.want {
				t.Fatalf("status %s want %s", got, tc.want)
			}
			if !reflect.DeepEqual(before, *cm) {
				t.Fatal("failed analysis changed request state")
			}
			if !cm.NeedsRetrieval() {
				t.Fatal("failed analysis disabled retrieval")
			}
		})
	}
}
func TestCompleteQueryResponseKeepsSuccessfulRouting(t *testing.T) {
	p := &PluginQueryUnderstand{}
	cm := &types.ChatManage{}
	cm.Query = "original"
	cm.RewriteQuery = "original"
	got := p.applyCompleteQueryResponse(cm, &types.ChatResponse{Content: `{"rewrite_query":"complete query","intent":"kb_search"}`, FinishReason: "stop"})
	if got != "accepted" || cm.RewriteQuery != "complete query" || !cm.NeedsRetrieval() {
		t.Fatalf("complete output not accepted: %s %#v", got, cm)
	}
}
