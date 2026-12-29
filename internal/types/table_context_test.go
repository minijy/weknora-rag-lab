package types

import "testing"

func TestTableContentOnlyRepeatsVerifiedFragmentHeader(t *testing.T) {
	const header = "| Product | Price |\n| --- | --- |"
	const body = "| A | 49 |\n"
	metadata := JSON(`{"chunking":{"strategy":"table","signal":"markdown_table_rows"}}`)
	for _, tc := range []struct {
		name, content, header string
		metadata              JSON
		want                  string
	}{
		{"fragment", body, header, metadata, header + "\n" + body},
		{"already complete", header + "\n" + body, header, metadata, header + "\n" + body},
		{"first group section", header + "\n" + body, "# Products", metadata, header + "\n" + body},
		{"ordinary prose", "Unchanged paragraph.", "# Heading", nil, "Unchanged paragraph."},
		{"legacy row", body, header, nil, body},
		{"malformed metadata", body, header, JSON(`{`), body},
		{"empty body", "", header, metadata, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &SearchResult{Content: tc.content, ContextHeader: tc.header, ChunkMetadata: tc.metadata}
			if got := r.TableContent(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			if r.Content != tc.content || r.ContextHeader != tc.header {
				t.Fatal("mutated source evidence")
			}
		})
	}
}
