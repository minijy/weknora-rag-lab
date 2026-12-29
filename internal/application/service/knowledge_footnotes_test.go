package service

import (
	"github.com/Tencent/WeKnora/internal/types"
	"strings"
	"testing"
)

func TestPDFFootnotesAreSamePageConservativeAndSourcePreserving(t *testing.T) {
	loc := func(page int, top float64, quote string) types.SourceLocators {
		return types.SourceLocators{{Type: types.SourceLocatorPDF, Page: page, BBox: []float64{.1, top, .9, top + .03}, Quote: quote}}
	}
	chunks := []types.ParsedChunk{
		{Content: "A decision ( f ).", SourceLocators: loc(3, .2, "A decision ( f ).")},
		{Content: "(f) Reference 42.", SourceLocators: loc(3, .85, "(f) Reference 42.")},
		{Content: "Other page (f).", SourceLocators: loc(4, .2, "Other page (f).")},
		{Content: "(f) Another note.", SourceLocators: loc(5, .85, "(f) Another note.")},
		{Content: "(f) Conflicting note.", SourceLocators: loc(5, .88, "(f) Conflicting note.")},
		{Content: "Ambiguous (f).", SourceLocators: loc(5, .2, "Ambiguous (f).")},
		{Content: "(a) ordinary list", SourceLocators: loc(3, .3, "(a) ordinary list")},
	}
	attachPDFFootnotes(chunks)
	if chunks[0].Content != "A decision ( f )." {
		t.Fatal("source changed")
	}
	enriched := types.AppendLinkedFootnotes(chunks[0].Content, chunks[0].Metadata)
	if !strings.Contains(enriched, "(f) Reference 42.") {
		t.Fatal("missing note")
	}
	for _, i := range []int{1, 2, 3, 4, 5, 6} {
		if len(chunks[i].Metadata) != 0 {
			t.Fatalf("incorrect note association %d", i)
		}
	}
	attachPDFFootnotes(chunks)
	if strings.Count(types.AppendLinkedFootnotes(chunks[0].Content, chunks[0].Metadata), "Reference 42") != 1 {
		t.Fatal("duplicate note")
	}
}
