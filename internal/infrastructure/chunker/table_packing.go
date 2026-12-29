package chunker

import "strings"

// packMarkdownTables packs complete rows using the existing character budget.
// Source bodies and offsets stay exact; repeated column labels are context,
// never invented source text. Non-Markdown worksheet records keep their own
// physical-row handling and oversized rows keep the column projection path.
func packMarkdownTables(source []rune, blocks []autoBlock, budget int) []autoBlock {
	var packed []autoBlock
	for i := 0; i < len(blocks); {
		h := blocks[i]
		if h.signal != "markdown_table_header" || i+1 == len(blocks) || blocks[i+1].kind != "table_row" {
			packed = append(packed, h)
			i++
			continue
		}
		end := i + 1
		for end < len(blocks) && blocks[end].kind == "table_row" &&
			strings.HasPrefix(blocks[end].signal, "markdown_") && blocks[end].start == blocks[end-1].end {
			end++
		}
		section := autoHeader(h.header, budget)
		contextSize := func(header string) int {
			if header == "" {
				return 0
			}
			return runeLen(header) + 2
		}
		if blocks[end-1].end-h.start+contextSize(section) <= budget {
			h.end, h.kind, h.signal = blocks[end-1].end, "table", "markdown_table_complete"
			h.header = section
			packed = append(packed, h)
			i = end
			continue
		}
		// Repeat the entire original header, including the Markdown rule.
		// Don't run it through autoHeader's prose-oriented tail truncation.
		columns := strings.TrimSpace(string(source[h.start:h.end]))
		cursor := i + 1
		first := true
		for cursor < end {
			b := blocks[cursor]
			header := columns
			if first {
				b.start, header = h.start, section
			}
			if b.end-b.start+contextSize(header) > budget {
				// An individual row or the header itself exceeds the budget.
				// Preserve the existing source-safe column fragmentation path.
				if first {
					packed = append(packed, h)
				}
				packed = append(packed, blocks[cursor])
				cursor++
				first = false
				continue
			}
			b.kind, b.signal, b.header = "table", "markdown_table_rows", header
			b.tableColumns = ""
			cursor++
			for cursor < end && blocks[cursor].end-b.start+contextSize(header) <= budget {
				b.end = blocks[cursor].end
				cursor++
			}
			packed = append(packed, b)
			first = false
		}
		i = end
	}
	return packed
}
