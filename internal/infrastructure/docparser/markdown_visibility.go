package docparser

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// readVisibleMarkdown applies only to native Markdown, never converted Office
// markers or plain text. Goldmark is already used in this repository. Its AST
// keeps fenced/indented/inline code and nested containers out of this conservative
// projection: only closed column-zero, document-level HTML comment blocks go.
func readVisibleMarkdown(source string) *types.ReadResult {
	raw := []byte(source)
	tree := goldmark.DefaultParser().Parse(text.NewReader(raw))
	type span struct {
		Start int `json:"start"`
		End   int `json:"end"`
	}
	var removed []span
	for n := tree.FirstChild(); n != nil; n = n.NextSibling() {
		block, ok := n.(*ast.HTMLBlock)
		if !ok || block.HTMLBlockType != ast.HTMLBlockType2 || block.Lines().Len() == 0 {
			continue
		}
		first := block.Lines().At(0)
		start, end := first.Start, block.Lines().At(block.Lines().Len()-1).Stop
		if block.HasClosure() {
			end = block.ClosureLine.Stop
		}
		if start > 0 && raw[start-1] != '\n' {
			continue
		}
		if !bytes.HasPrefix(raw[start:end], []byte("<!--")) {
			continue
		}
		close := bytes.Index(raw[start+4:end], []byte("-->"))
		if close < 0 {
			continue
		} // Never erase an uncertain/unclosed remainder.
		removed = append(removed, span{start, start + 4 + close + 3})
	}
	result := &types.ReadResult{MarkdownContent: source}
	if len(removed) == 0 {
		return result
	}
	// Positions on the wire are original decoded Unicode offsets, not UTF-8
	// bytes or offsets into the shortened text. Only unchanged source runs map.
	runeAt := make([]int, len(raw)+1)
	count := 0
	for pos := range source {
		runeAt[pos] = count
		count++
	}
	runeAt[len(raw)] = count
	bom := 0
	if strings.HasPrefix(source, "\ufeff") {
		bom = 1
	}
	var out strings.Builder
	outputPos := 0
	appendSource := func(start, end int) {
		for start < end {
			stop := end
			if lineEnd := bytes.IndexByte(raw[start:end], '\n'); lineEnd >= 0 {
				stop = start + lineEnd + 1
			}
			part := source[start:stop]
			out.WriteString(part)
			length := utf8.RuneCountInString(part)
			mappedStart, outputStart := start, outputPos
			if start == 0 && bom == 1 {
				mappedStart = 3
				outputStart++
			}
			if mappedStart < stop {
				result.SourceBlocks = append(result.SourceBlocks, types.SourceBlock{
					Start: outputStart, End: outputPos + length,
					Locator: types.SourceLocator{Type: types.SourceLocatorText, Mapping: "exact", Start: runeAt[mappedStart] - bom, End: runeAt[stop] - bom},
				})
			}
			outputPos += length
			start = stop
		}
	}
	originalPos := 0
	unicodeSpans := make([]span, 0, len(removed))
	for _, s := range removed {
		appendSource(originalPos, s.Start)
		// Keep each original CR/LF exactly, with its own original location.
		for p := s.Start; p < s.End; p++ {
			if raw[p] == '\r' || raw[p] == '\n' {
				appendSource(p, p+1)
			}
		}
		unicodeSpans = append(unicodeSpans, span{runeAt[s.Start], runeAt[s.End]})
		originalPos = s.End
	}
	appendSource(originalPos, len(raw))
	result.MarkdownContent = out.String()
	spansJSON, _ := json.Marshal(unicodeSpans)
	result.Metadata = map[string]string{
		"markdown_projection":                "top_level_comments_v1",
		"markdown_hidden_comment_blocks":     strconv.Itoa(len(removed)),
		"markdown_hidden_comment_spans":      string(spansJSON),
		"markdown_hidden_comment_span_units": "decoded_original_runes_including_bom",
	}
	return result
}
