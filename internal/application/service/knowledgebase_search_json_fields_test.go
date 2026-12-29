package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestMarkJSONFieldSupplementsRequiresAnAnchoredRecord(t *testing.T) {
	hit := func(id, field string) *types.IndexWithScore {
		return &types.IndexWithScore{KnowledgeID: id, Content: id + ".json\nJSON path: /" + field + "\n\nfield value"}
	}
	strong := hit("strong", "title")
	wanted := hit("strong", "effective_on")
	duplicate := hit("strong", "effective_on")
	unrelated := hit("other", "effective_on")
	prose := hit("strong", "description")
	pool := []*types.IndexWithScore{strong, wanted, duplicate, unrelated, prose}
	markJSONFieldSupplements("When did the rule take effect?", pool, [][]*types.IndexWithScore{{strong}}, nil)
	if !wanted.JSONFieldSupplement || duplicate.JSONFieldSupplement || unrelated.JSONFieldSupplement ||
		prose.JSONFieldSupplement || strong.JSONFieldSupplement || wanted.Score != 0 {
		t.Fatal("only the requested field in the anchored record should be marked without changing score")
	}
}
