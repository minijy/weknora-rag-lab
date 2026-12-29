package chatpipeline

import (
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/types"
	"os"
	"reflect"
	"testing"
)

func TestArchivedQueryResponsesPreserveOriginalRetrieval(t *testing.T) {
	p := os.Getenv("WEKNORA_QUERY_RESPONSE_REPLAY")
	if p == "" {
		t.Skip("workspace archive driver")
	}
	raw, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	var rows []struct {
		Archive  string `json:"archive"`
		Response struct {
			Content string `json:"content"`
			Finish  string `json:"finish_reason"`
		} `json:"response"`
	}
	if e = json.Unmarshal(raw, &rows); e != nil {
		t.Fatal(e)
	}
	statuses := map[string]int{}
	for _, r := range rows {
		cm := &types.ChatManage{}
		cm.Query = "原始问题 original question"
		cm.RewriteQuery = cm.Query
		cm.Intent = types.IntentKBSearch
		before := *cm
		plugin := &PluginQueryUnderstand{}
		status := plugin.applyCompleteQueryResponse(cm, &types.ChatResponse{Content: r.Response.Content, FinishReason: r.Response.Finish})
		statuses[status]++
		if status == "accepted" || !reflect.DeepEqual(before, *cm) || !cm.NeedsRetrieval() {
			t.Fatalf("archive %s unexpectedly changed retrieval", r.Archive)
		}
	}
	t.Logf("replayed %d actual archived model responses: %v", len(rows), statuses)
	if len(rows) != 22 || statuses["incomplete_response"] != 22 {
		t.Fatal("archive denominator/status changed")
	}
}
