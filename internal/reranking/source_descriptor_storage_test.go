package reranking

import (
	"bytes"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestSourceDescriptorStorageRejectsInvalidMetadataWithoutMutation(t *testing.T) {
	for _, raw := range []string{`broken`, `[]`, `"text"`} {
		knowledge := &types.Knowledge{Metadata: types.JSON(raw)}
		before := append([]byte(nil), knowledge.Metadata...)
		if SetSourceDescriptor(knowledge, SourceDescriptor{CatalogID: "catalog"}) == nil {
			t.Fatal("invalid metadata accepted")
		}
		if !bytes.Equal(before, knowledge.Metadata) {
			t.Fatal("failed update destroyed previous metadata")
		}
	}
	if SetSourceDescriptor(nil, SourceDescriptor{CatalogID: "catalog"}) == nil {
		t.Fatal("nil knowledge accepted")
	}
	knowledge := &types.Knowledge{Metadata: types.JSON(`{"keep":1}`)}
	if SetSourceDescriptor(knowledge, SourceDescriptor{}) == nil || string(knowledge.Metadata) != `{"keep":1}` {
		t.Fatal("missing catalog changed stored metadata")
	}
}
