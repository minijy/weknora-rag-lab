package reranking

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// SetSourceDescriptor stores a catalog-owned descriptor as a JSON string in
// system metadata. GetMetadata deliberately stringifies metadata values, so
// storing a nested object would produce Go map syntax and break resolution.
// The caller persists the knowledge through its normal authorized repository.
// This method changes no content, custom metadata, vectors or keyword index.
func SetSourceDescriptor(knowledge *types.Knowledge, descriptor SourceDescriptor) error {
	if knowledge == nil || strings.TrimSpace(descriptor.CatalogID) == "" {
		return fmt.Errorf("knowledge and source catalog ID are required")
	}
	var metadata map[string]json.RawMessage
	if len(knowledge.Metadata) > 0 {
		if err := json.Unmarshal(knowledge.Metadata, &metadata); err != nil {
			return fmt.Errorf("invalid existing system metadata: %w", err)
		}
	}
	if metadata == nil {
		metadata = map[string]json.RawMessage{}
	}
	raw, err := json.Marshal(descriptor)
	if err != nil {
		return err
	}
	metadata[SourceDescriptorMetadataKey], err = json.Marshal(string(raw))
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	knowledge.Metadata = types.JSON(encoded)
	return nil
}
