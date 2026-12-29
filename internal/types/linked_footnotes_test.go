package types

import (
	"strings"
	"testing"
)

func TestLinkedFootnotesPreserveEvidenceAndCitationRegions(t *testing.T) {
	const body = "Decision (f)."
	metadata := JSON(`{"linked_pdf_footnotes":[{"text":"(f) Reference 42.","locators":[{"type":"pdf","page":3,"bbox":[0.1,0.85,0.9,0.9]}]},{"text":"(f) Reference 42."}]}`)
	chunk := &Chunk{Content: body, Metadata: metadata}
	result := &SearchResult{Content: body, ChunkMetadata: metadata}
	for _, input := range []string{chunk.EmbeddingContent(), result.TableContent()} {
		if strings.Count(input, "(f) Reference 42.") != 1 {
			t.Fatalf("missing or duplicate note: %q", input)
		}
		if AppendLinkedFootnotes(input, metadata) != input {
			t.Fatal("enrichment not idempotent")
		}
	}
	if chunk.Content != body || result.Content != body {
		t.Fatal("source body changed")
	}
	locators := LinkedFootnoteLocators(metadata)
	if len(locators) != 1 || locators[0].Page != 3 {
		t.Fatalf("missing footnote source region: %+v", locators)
	}
	for _, invalid := range []JSON{nil, JSON(`{`), JSON(`{"linked_pdf_footnotes":[]}`)} {
		if AppendLinkedFootnotes(body, invalid) != body {
			t.Fatal("ordinary evidence changed")
		}
	}
}
