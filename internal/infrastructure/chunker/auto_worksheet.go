package chunker

import "strings"

func worksheetBlocks(source []rune, rows []WorksheetRow) []autoBlock {
	if len(rows) == 0 {
		return nil
	}
	blocks := make([]autoBlock, 0, len(rows))
	lastEnd, lastRow := 0, 0
	sheet, columns := "", ""
	hasRecords := false
	for _, row := range rows {
		if row.Sheet == "" || row.Number <= 0 || row.Start < lastEnd || row.End <= row.Start ||
			row.End > len(source) || strings.TrimSpace(string(source[lastEnd:row.Start])) != "" {
			return nil
		}
		if row.Sheet != sheet {
			sheet, columns, lastRow, hasRecords = row.Sheet, "", 0, false
		}
		if row.Number <= lastRow {
			return nil
		}
		lastEnd, lastRow = row.End, row.Number

		// Flatten line breaks for classification only. The emitted body and
		// offsets always address the original parser text.
		display := flattenWorksheetLabel(string(source[row.Start:row.End]))
		block := autoBlock{start: row.Start, end: row.End, rowLine: row.Number, sourceRow: true}
		switch {
		case !autoSheetRow.MatchString(display):
			block.kind, block.signal = "table_header", "worksheet_preamble"
		case strings.HasPrefix(display, "A: 序号,") ||
			(!hasRecords && columns == "" && !autoWorksheetID.MatchString(display) &&
				len(worksheetColumnNames(display)) >= 2):
			columns = display
			block.kind, block.signal = "table_header", "worksheet_column_labels"
		default:
			hasRecords = true
			block.kind, block.signal, block.header = "table_row", "worksheet_record", columns
			block.tableColumns = columns
			if id := autoWorksheetID.FindString(display); id != "" {
				block.header = mergeBreadcrumbs(columns, strings.TrimSuffix(id, ","))
			}
		}
		blocks = append(blocks, block)
	}
	if strings.TrimSpace(string(source[lastEnd:])) != "" {
		return nil
	}
	return blocks
}

// Retain the existing context and splitting decisions for rows already
// represented by an inferred block with the correct source boundaries.
func alignWorksheetBlocks(source []rune, inferred, physical []autoBlock) []autoBlock {
	if len(physical) == 0 {
		return inferred
	}
	repaired := false
	i := 0
	for index, row := range physical {
		for i < len(inferred) && inferred[i].end <= row.start {
			i++
		}
		if i < len(inferred) && inferred[i].start < row.end &&
			onlyWorksheetGap(source, inferred[i].start, row.start) &&
			onlyWorksheetGap(source, inferred[i].end, row.end) &&
			(row.signal != "worksheet_record" || inferred[i].signal == row.signal) {
			matched := inferred[i]
			matched.start, matched.end = row.start, row.end
			physical[index] = matched
		} else if row.signal == "worksheet_record" {
			repaired = true
		}
	}
	if !repaired {
		return inferred
	}
	return physical
}

func onlyWorksheetGap(source []rune, a, b int) bool {
	return a == b || strings.TrimSpace(string(source[min(a, b):max(a, b)])) == ""
}
