package types

import (
	"encoding/json"
	"regexp"
	"strings"
)

var tableContextRule = regexp.MustCompile(`^\|?\s*:?-{3,}:?\s*(?:\|\s*:?-{3,}:?\s*)+\|?$`)

// TableContent carries the original column labels into generation as well as
// indexing/reranking. Content and its source offsets remain unmodified. Only
// packed table fragments with a complete Markdown header are affected; prose,
// complete tables and projected oversized cells keep their existing behavior.
func (r *SearchResult) TableContent() string {
	if r == nil {
		return ""
	}
	return AppendLinkedFootnotes(r.tableContent(), r.ChunkMetadata)
}

func (r *SearchResult) tableContent() string {
	if r == nil {
		return ""
	}
	var metadata struct {
		Chunking struct {
			Strategy string `json:"strategy"`
			Signal   string `json:"signal"`
		} `json:"chunking"`
	}
	if len(r.ChunkMetadata) == 0 || json.Unmarshal(r.ChunkMetadata, &metadata) != nil ||
		metadata.Chunking.Strategy != "table" || metadata.Chunking.Signal != "markdown_table_rows" {
		return r.Content
	}
	header := strings.TrimSpace(r.ContextHeader)
	lines := strings.Split(header, "\n")
	if len(lines) != 2 || !tableContextRule.MatchString(strings.TrimSpace(lines[1])) ||
		strings.TrimSpace(r.Content) == "" || strings.HasPrefix(strings.TrimSpace(r.Content), header) {
		return r.Content
	}
	return header + "\n" + r.Content
}
