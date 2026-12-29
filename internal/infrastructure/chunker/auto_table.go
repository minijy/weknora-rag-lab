package chunker

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

func wrappedWorksheetLabels(line string) bool {
	first := autoSheetField.FindStringIndex(line)
	if first == nil || autoSheetRow.MatchString(line) {
		return false
	}
	prefix := strings.TrimSpace(line[:first[0]])
	return prefix != "" && !strings.ContainsAny(prefix, ":：|。") && runeLen(prefix) <= 32
}

// Project only the columns present in a fragment. Context is repeated, while
// the chunk body and offsets still point to the exact source slice.
func autoWideTableRow(body []rune, block autoBlock, cfg SplitterConfig) []Chunk {
	labels := splitTableCells(strings.TrimSpace(block.tableColumns))
	if len(labels) < 4 || labels[0] != "" || labels[len(labels)-1] != "" || len(body) == 0 || body[0] != '|' {
		return nil
	}
	labels = labels[1 : len(labels)-1]
	boundaries := []int{0}
	backslashes := 0
	for i, r := range body {
		if r == '\\' {
			backslashes++
			continue
		}
		if r == '|' && i > 0 && backslashes%2 == 0 {
			boundaries = append(boundaries, i+1)
		}
		backslashes = 0
	}
	if len(boundaries) != len(labels)+1 || strings.TrimSpace(string(body[boundaries[len(labels)]:])) != "" {
		return nil
	}
	boundaries[len(labels)] = len(body)
	key := strings.TrimSpace(string(body[1 : boundaries[1]-1]))
	return projectTableFragments(body, boundaries, labels, tableRowContext(block, key, cfg.ChunkSize), cfg)
}

func autoWideWorksheetRow(body []rune, block autoBlock, cfg SplitterConfig) []Chunk {
	breaks := autoFields(body, block.signal)
	if len(breaks) == 0 {
		return nil
	}
	boundaries := append(append([]int{0}, breaks...), len(body))
	labels := make([]string, len(boundaries)-1)
	byColumn := worksheetColumnNames(block.tableColumns)
	var key, fallbackKey, scope, subject string
	for i := range labels {
		field := strings.TrimSpace(string(body[boundaries[i]:boundaries[i+1]]))
		column, value, ok := strings.Cut(field, ": ")
		if !ok {
			continue
		}
		name := byColumn[column]
		value = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(value), ","))
		if heading, data, ok := strings.Cut(value, " = "); ok && strings.Contains(heading, " / ") {
			name = heading
			value = data
		}
		labels[i] = column
		if name != "" {
			labels[i] = column + ": " + name
		}
		_, leaf, hasParent := strings.Cut(name, " / ")
		if hasParent {
			name = leaf
		}
		if block.sourceRow {
			value = flattenWorksheetLabel(value)
		}
		if value == "" || strings.ContainsAny(value, "\n|") {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "违法行为", "事项名称", "主项名称", "子项名称", "权责事项名称", "项目名称", "产品名称",
			"item name", "item description", "product name":
			if subject == "" {
				subject = name + ": " + value
			}
		}
		if runeLen(value) > 20 {
			continue
		}
		if column == "A" {
			fallbackKey = column + ": " + value
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "序号", "编号", "项目编号", "记录编号", "id", "item id", "record id", "item number":
			if key == "" {
				key = column + ": " + value
			}
		case "档次", "裁量阶次", "违法程度", "等级", "级别", "tier", "severity", "level":
			if scope == "" {
				scope = name + ": " + value
			}
		}
	}
	if key == "" {
		key = fallbackKey
	}
	if key != "" && scope != "" && runeLen(key)+runeLen(scope)+3 <= min(40, cfg.ChunkSize/8) {
		key += " | " + scope
	}
	context := tableRowContext(block, key, cfg.ChunkSize)
	// Reserve room for the projected columns. This is context from the same
	// worksheet row; the fragment body still contains only original cells.
	subjectBudget := min(64, min(180, cfg.ChunkSize/3)-runeLen(context)-27)
	if subject != "" && subjectBudget >= 18 {
		if runes := []rune(subject); len(runes) > subjectBudget {
			subject = string(runes[:subjectBudget-1]) + "…"
		}
		context += " | " + subject
	}
	return projectTableFragments(body, boundaries, labels, context, cfg)
}

func worksheetColumnNames(header string) map[string]string {
	row := []rune(header)
	boundaries := append(append([]int{0}, autoFields(row, "worksheet_record")...), len(row))
	names := make(map[string]string)
	for i := 0; i+1 < len(boundaries); i++ {
		field := strings.TrimSpace(string(row[boundaries[i]:boundaries[i+1]]))
		column, label, ok := strings.Cut(strings.TrimSuffix(field, ","), ": ")
		label = flattenWorksheetLabel(label)
		// The trailing breadcrumb may be a row ID. Only accept short labels
		// containing letters, leaving column letters for uncertain cases.
		if ok && !strings.ContainsAny(label, "\n=|") && runeLen(label) <= 80 &&
			strings.IndexFunc(label, unicode.IsLetter) >= 0 {
			names[column] = label
		}
	}
	return names
}

func flattenWorksheetLabel(label string) string {
	lines := strings.Split(label, "\n")
	joined := strings.TrimSpace(lines[0])
	for _, line := range lines[1:] {
		next := strings.TrimSpace(line)
		if next == "" {
			continue
		}
		end, _ := utf8.DecodeLastRuneInString(joined)
		start, _ := utf8.DecodeRuneInString(next)
		if joined != "" && !(unicode.Is(unicode.Han, end) && unicode.Is(unicode.Han, start)) {
			joined += " "
		}
		joined += next
	}
	return joined
}

func tableRowContext(block autoBlock, key string, budget int) string {
	context := "Source line " + strconv.Itoa(block.rowLine)
	if key != "" && runeLen(key) <= min(40, budget/8) {
		context += " | Record: " + key
	}
	if block.section != "" && runeLen(block.section)+runeLen(context)+3 <= min(68, budget/4) {
		context += " | " + block.section
	}
	return context
}

func projectTableFragments(body []rune, boundaries []int, labels []string, rowContext string, cfg SplitterConfig) []Chunk {
	budget := cfg.ChunkSize
	contextLimit := min(180, budget/3)
	labelBudget := contextLimit - runeLen(rowContext) - 3
	if labelBudget < 10 {
		return nil
	}
	for i, label := range labels {
		label = strings.TrimSpace(label)
		if label == "" {
			label = "Column " + strconv.Itoa(i+1)
		}
		if runes := []rune(label); len(runes) > labelBudget {
			lead := strconv.Itoa(i+1) + ": …"
			if len(runes) > labelBudget-runeLen(lead) {
				label = lead + string(runes[len(runes)-labelBudget+runeLen(lead):])
			}
		}
		labels[i] = label
	}
	var chunks []Chunk
	for first := 0; first < len(labels); {
		last := first + 1
		context := rowContext + " | " + labels[first]
		for last < len(labels) {
			next := context + " | " + labels[last]
			if runeLen(next) > contextLimit || boundaries[last+1]-boundaries[first]+runeLen(next)+2 > budget {
				break
			}
			context = next
			last++
		}
		start, end := boundaries[first], boundaries[last]
		fragment := body[start:end]
		limit := budget - runeLen(context) - 2
		rows, _ := autoWindows(fragment, context, limit, min(cfg.ChunkOverlap, limit/3), autoSentenceBreaks(fragment), false)
		for _, row := range rows {
			row.Start += start
			row.End += start
			chunks = append(chunks, row)
		}
		first = last
	}
	return chunks
}
