package chunker

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
)

// AutoDecision is persisted alongside the source offsets of an indexed chunk.
type AutoDecision struct {
	Strategy string        `json:"strategy"`
	Signal   string        `json:"signal"`
	Rejected []string      `json:"rejected,omitempty"`
	Attempts []AutoAttempt `json:"attempts,omitempty"`
}

type AutoAttempt struct {
	Strategy string `json:"strategy"`
	Reason   string `json:"reason"`
}

type autoBlock struct {
	start, end            int
	kind, signal, header  string
	rowLine               int
	tableColumns, section string
	sourceRow             bool
}

var (
	autoCase        = regexp.MustCompile(`^\*{0,2}案例[〇零一二三四五六七八九十百0-9]+\*{0,2}$`)
	autoCaseNumber  = regexp.MustCompile(`^(?:文号[：:]\s*)?[\p{Han}()（）]{1,24}\s*[（(〔\[]\s*(?:19|20)[0-9]{2}\s*[）)〕\]]\s*(?:第\s*)?[\p{Han}A-Z0-9-]{1,20}\s*号$`)
	autoWorksheetID = regexp.MustCompile(`^[A-Z]{1,3}: [0-9]+,`)
	autoSlide       = regexp.MustCompile(`^<!-- Slide number: [0-9]+ -->$`)
	autoAppendix    = regexp.MustCompile(`^附件[〇零一二三四五六七八九十百0-9]+[：:]`)
	autoArticle     = regexp.MustCompile(`^\*{0,2}(第[〇零一二三四五六七八九十百千万0-9]+条)\*{0,2}(?:[\s　]|[\x{4e00}-\x{9fff}]|$)`)
	autoSection     = regexp.MustCompile(`^\*{0,2}第[〇零一二三四五六七八九十百千万0-9]+[编章节]\*{0,2}(?:[\s　]|[\x{4e00}-\x{9fff}]|$)`)
	autoSheetRow    = regexp.MustCompile(`^[A-Z]{1,3}: .+,[A-Z]{1,3}: `)
	autoSheetField  = regexp.MustCompile(`,[A-Z]{1,3}: `)
	autoTableRule   = regexp.MustCompile(`^\|?\s*:?-{3,}:?\s*(?:\|\s*:?-{3,}:?\s*)+\|?$`)
	autoLimitColumn = regexp.MustCompile(`^(MIN|TYP(?:ICAL)?|MAX|(?:TESTED|DESIGN) LIMIT)(?:\(\d+\))?$`)
)

func autoBlocks(text []rune) []autoBlock {
	var lines []autoBlock
	for start := 0; start < len(text); {
		end := start
		for end < len(text) && text[end] != '\n' {
			end++
		}
		if end < len(text) {
			end++
		}
		lines = append(lines, autoBlock{start: start, end: end})
		start = end
	}

	var blocks []autoBlock
	hierarchy := NewHeadingHierarchy()
	section, sheetHeader, tableHeader, tableColumns := "", "", "", ""
	var specificationTable bool
	var fence markdownFence
	for i, line := range lines {
		raw := strings.TrimSpace(string(text[line.start:line.end]))
		wasInsideFence := fence.length > 0
		inFence, delimiter := fence.consume(string(text[line.start:line.end]))
		line.kind, line.signal = "paragraph", "unstructured_text"
		line.header = mergeBreadcrumbs(hierarchy.BreadcrumbWithHashes(), section)
		joinPrevious := false
		switch {
		case inFence:
			line.kind, line.signal = "literal", "fenced_code"
			joinPrevious = i > 0 && blocks[len(blocks)-1].kind == "literal"
			if delimiter && !wasInsideFence && joinPrevious {
				previous := blocks[len(blocks)-1]
				joinPrevious = !jsonFenceInfo(raw) &&
					!jsonFenceInfo(string(text[previous.start:previous.end]))
			}
		case strings.Count(raw, "|") >= 2 && i+1 < len(lines) &&
			autoTableRule.MatchString(strings.TrimSpace(string(text[lines[i+1].start:lines[i+1].end]))):
			tableColumns = raw
			tableHeader = compactSpecificationHeader(raw)
			specificationTable = tableHeader != raw
			line.kind, line.signal = "table_header", "markdown_table_header"
		case tableHeader != "" && autoTableRule.MatchString(raw):
			line.kind, line.signal = "table_header", "markdown_table_header"
			joinPrevious = true
		case tableHeader != "" && strings.Count(raw, "|") >= 2:
			line.rowLine, line.tableColumns, line.section = i+1, tableColumns, line.header
			line.kind, line.signal, line.header = "table_row", "markdown_table_row", tableHeader
			if specificationTable {
				line.signal = "markdown_specification_row"
			}
		case len(blocks) > 0 && blocks[len(blocks)-1].signal == "worksheet_column_labels" &&
			wrappedWorksheetLabels(raw):
			// A header cell can contain a hard line break before subsequent
			// columns. Keep the full header and leave its original offsets intact.
			previous := blocks[len(blocks)-1]
			sheetHeader = strings.TrimSpace(string(text[previous.start:line.end]))
			joinPrevious = true
		case autoSheetRow.MatchString(raw):
			tableHeader = ""
			if strings.HasPrefix(raw, "A: 序号,") || (sheetHeader == "" && !autoWorksheetID.MatchString(raw)) {
				sheetHeader = raw
				line.kind, line.signal = "table_header", "worksheet_column_labels"
			} else {
				line.kind, line.signal, line.header = "table_row", "worksheet_record", sheetHeader
				line.tableColumns = sheetHeader
				line.rowLine = i + 1
				if id := autoWorksheetID.FindString(raw); id != "" {
					line.header = mergeBreadcrumbs(sheetHeader, strings.TrimSuffix(id, ","))
				}
			}
		default:
			tableHeader = ""
			switch {
			case len(blocks) > 0 && blocks[len(blocks)-1].signal == "worksheet_record" &&
				autoSheetField.MatchString(raw):
				// A wrapped cell can start with a legal article or section
				// number. The remaining column markers still bind it to the row.
				joinPrevious = true
			case len(raw) > 1 && raw[0] == '#' && strings.HasPrefix(strings.TrimLeft(raw, "#"), " "):
				hierarchy.Observe(raw)
				section = ""
				line.kind, line.signal, line.header = "structure", "markdown_heading", hierarchy.BreadcrumbWithHashes()
			case autoCaseNumber.MatchString(raw):
				section = raw
				line.kind, line.signal, line.header = "structure", "legal_case_number", section
			case autoSlide.MatchString(raw) || autoAppendix.MatchString(raw) || autoCase.MatchString(raw):
				section = raw
				line.kind, line.signal, line.header = "structure", "document_section_marker", section
			case autoSection.MatchString(raw):
				section = strings.Trim(raw, "*")
				line.kind, line.signal, line.header = "structure", "legal_section", hierarchy.BreadcrumbWithHashes()
			case autoArticle.MatchString(raw):
				line.kind, line.signal = "structure", "legal_article"
				line.header = mergeBreadcrumbs(line.header, autoArticle.FindStringSubmatch(raw)[1])
			case len(blocks) > 0:
				prev := blocks[len(blocks)-1]
				// Preserve wrapped paragraphs and articles. A blank line starts a new prose paragraph.
				joinPrevious = prev.kind == "structure" || (raw == "" && prev.kind == "literal") ||
					(prev.signal == "worksheet_record" && raw != "" &&
						!strings.HasPrefix(raw, "A: ") &&
						strings.TrimSpace(string(text[lines[i-1].start:lines[i-1].end])) != "") ||
					(prev.kind == "paragraph" &&
						(raw == "" || strings.TrimSpace(string(text[lines[i-1].start:lines[i-1].end])) != ""))
			}
		}
		if joinPrevious {
			blocks[len(blocks)-1].end = line.end
		} else {
			blocks = append(blocks, line)
		}
	}
	return blocks
}

func compactSpecificationHeader(raw string) string {
	if !strings.Contains(raw, " / ") || strings.Contains(raw, `\|`) {
		return raw
	}
	var fields []string
	var models []string
	var labels []string
	modelPosition := -1
	for _, rawCell := range strings.Split(strings.Trim(raw, "|"), "|") {
		cell := strings.TrimSpace(rawCell)
		if cell == "" {
			continue
		}
		group, label, ok := strings.Cut(cell, " / ")
		column := autoLimitColumn.FindStringSubmatch(label)
		if !ok || len(column) == 0 {
			fields = append(fields, cell)
			continue
		}
		if modelPosition < 0 {
			modelPosition = len(fields)
			fields = append(fields, "")
		}
		if len(models) == 0 || models[len(models)-1] != group {
			models = append(models, group)
			labels = append(labels, column[1])
		} else {
			labels[len(labels)-1] += ", " + column[1]
		}
	}
	if len(models) < 2 {
		return raw
	}
	modelFields := make([]string, 0, len(models))
	names := ""
	for i, model := range models {
		if i > 0 && labels[i] == labels[i-1] {
			names += ", " + model
			modelFields[len(modelFields)-1] = names + ": " + labels[i]
		} else {
			names = model
			modelFields = append(modelFields, names+": "+labels[i])
		}
	}
	fields[modelPosition] = strings.Join(modelFields, " | ")
	return strings.Join(fields, " | ")
}

func splitAuto(text string, cfg SplitterConfig) ParentChildResult {
	return splitAutoWithRows(text, cfg, nil)
}

func splitAutoWithRows(text string, cfg SplitterConfig, rows []WorksheetRow) ParentChildResult {
	source := []rune(text)
	blocks := autoBlocks(source)
	blocks = alignWorksheetBlocks(source, blocks, worksheetBlocks(source, rows))
	blocks = packMarkdownTables(source, blocks, cfg.ChunkSize)
	blocks = autoJSONBlocks(source, blocks, cfg.ChunkSize)
	if cfg.SemanticModelURL != "" {
		blocks = isolateMixedProse(source, blocks, cfg.ChunkSize)
	}
	var result ParentChildResult
	var modelFailure, semanticFailure string
	for i := 0; i < len(blocks); i++ {
		block := blocks[i]
		header := autoHeader(block.header, cfg.ChunkSize)
		if block.kind == "table" {
			header = block.header // already budgeted; keep every column label
		}
		limit := cfg.ChunkSize
		if header != "" {
			limit -= runeLen(header) + 2
		}
		// Pack adjacent ordinary paragraphs in the same section. Keep numbered
		// articles independently retrievable.
		for block.kind == "paragraph" && i+1 < len(blocks) &&
			blocks[i+1].kind == block.kind && blocks[i+1].header == block.header &&
			blocks[i+1].end-block.start <= limit {
			i++
			block.end = blocks[i].end
		}

		body := source[block.start:block.end]
		if strings.TrimSpace(string(body)) == "" {
			continue
		}
		decision := &AutoDecision{Strategy: block.kind, Signal: block.signal}
		if block.sourceRow {
			decision.Attempts = append(decision.Attempts, AutoAttempt{Strategy: block.kind, Reason: "parser_worksheet_row"})
		}
		var chunks []Chunk
		if block.tableColumns != "" && block.signal != "worksheet_record" &&
			(len(body) > limit || (block.signal == "markdown_table_row" && runeLen(block.header) > runeLen(header))) {
			chunks = autoWideTableRow(body, block, cfg)
		}
		if block.signal == "worksheet_record" && len(body) > limit {
			chunks = autoWideWorksheetRow(body, block, cfg)
		}
		if len(chunks) == 0 {
			chunks = autoCandidate(body, header, limit, cfg, decision, &modelFailure)
		} else {
			decision.Attempts = append(decision.Attempts, AutoAttempt{Strategy: "table_row", Reason: "projected_column_context"})
		}
		if cfg.SemanticModelURL != "" {
			chunks = refineAutoProse(body, header, limit, cfg, block, chunks, decision, &semanticFailure)
		}
		if reason := validateAuto(body, chunks, cfg.ChunkSize); reason != "" {
			decision.Rejected = append(decision.Rejected, decision.Strategy+": "+reason)
			decision.Strategy = "legacy"
			fallback := cfg
			fallback.ChunkSize = limit
			fallback.ChunkOverlap = min(cfg.ChunkOverlap, limit/2)
			chunks = SplitText(string(body), fallback)
			for j := range chunks {
				chunks[j].ContextHeader = header
			}
			if reason := validateAuto(body, chunks, cfg.ChunkSize); reason != "" {
				decision.Rejected = append(decision.Rejected, "legacy: "+reason)
				decision.Strategy = "bounded_window"
				var breaks []int
				if block.kind == "paragraph" || block.kind == "structure" {
					breaks = autoSentenceBreaks(body)
				}
				chunks, _ = autoWindows(body, header, limit, fallback.ChunkOverlap, breaks, false)
			}
		}
		if header != "" && len(body) > limit && (block.kind == "paragraph" || block.kind == "structure") {
			chunks = retainFittingProseSpans(body, chunks, header, limit, cfg.ChunkSize, decision)
		}
		parentIndex := -1
		if block.kind == "table_row" && len(chunks) > 1 {
			parentIndex = len(result.Parents)
			result.Parents = append(result.Parents, Chunk{
				Content: string(body), Start: block.start, End: block.end, Seq: parentIndex,
			})
		}
		for _, chunk := range chunks {
			chunk.Start += block.start
			chunk.End += block.start
			chunk.Seq = len(result.Children)
			chunk.AutoDecision = decision
			result.Children = append(result.Children, ChildChunk{Chunk: chunk, ParentIndex: parentIndex})
		}
	}
	// Parked for the generalization rebuild. See docs/architecture/weknora-generalization-handoff.md.
	// result.Children = retainLegalSubsectionWindows(source, result.Children, cfg.ChunkSize)

	return result
}

func autoHeader(header string, budget int) string {
	runes := []rune(header)
	limit := min(160, budget/4)
	if limit < 1 || budget <= limit+2 {
		return ""
	}
	if len(runes) > limit {
		// Keep the nearest section or record context.
		runes = runes[len(runes)-limit:]
	}
	return strings.TrimSpace(string(runes))
}

// Reserve room for a complete prose span that fits the total budget but
// would be split solely because of the context header.
func retainFittingProseSpans(body []rune, chunks []Chunk, header string, limit, budget int, decision *AutoDecision) []Chunk {
	breaks := slices.DeleteFunc(autoSentenceBreaks(body), func(end int) bool {
		return body[end-1] == ';' || body[end-1] == '；'
	})
	var additions []Chunk
	start, index := 0, 0
	for _, end := range append(breaks, len(body)) {
		for start < end && unicode.IsSpace(body[start]) {
			start++
		}
		span := end - start
		for index < len(chunks) && chunks[index].End < end {
			index++
		}
		if span > limit && span <= budget && (index == len(chunks) || chunks[index].Start > start) {
			additions = append(additions, Chunk{Content: string(body[start:end]), Start: start, End: end,
				ContextHeader: compactProseHeader(header, budget-span-2)})
		}
		start = end
	}
	if len(additions) == 0 {
		return chunks
	}
	merged := append(slices.Clone(chunks), additions...)
	sort.SliceStable(merged, func(i, j int) bool {
		if merged[i].Start != merged[j].Start {
			return merged[i].Start < merged[j].Start
		}
		return merged[i].End > merged[j].End
	})
	kept := merged[:0]
	for _, chunk := range merged {
		if len(kept) == 0 || chunk.End > kept[len(kept)-1].End {
			kept = append(kept, chunk)
		}
	}
	if validateAuto(body, kept, budget) != "" {
		return chunks
	}
	decision.Attempts = append(decision.Attempts, AutoAttempt{Strategy: decision.Strategy, Reason: "header_compacted_for_prose"})
	return kept
}

func compactProseHeader(header string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(header)
	if len(runes) <= limit {
		return header
	}
	start := len(runes) - limit
	for start < len(runes) && cutsLatinWord(runes, start) {
		start++
	}
	return strings.TrimSpace(string(runes[start:]))
}

func autoCandidate(body []rune, header string, limit int, cfg SplitterConfig, decision *AutoDecision, modelFailure *string) []Chunk {
	if len(body) <= limit {
		return []Chunk{{Content: string(body), ContextHeader: header, End: len(body)}}
	}
	var breaks []int
	overlap := min(cfg.ChunkOverlap, limit/2)
	wholeLines := decision.Strategy == "literal"
	switch decision.Strategy {
	case "table_row":
		breaks = autoFields(body, decision.Signal)
		overlap = 0
	case "literal":
		for i, r := range body {
			if r == '\n' {
				breaks = append(breaks, i+1)
			}
		}
	default:
		breaks = autoSentenceBreaks(body)
	}
	chunks, forced := autoWindows(body, header, limit, overlap, breaks, wholeLines)
	if !forced {
		return chunks
	}
	// Structured spans retain their original section or row route, even
	// when fitting the budget requires a bounded window inside the span.
	// SaT is only a last resort for over-budget prose.
	if decision.Strategy != "paragraph" {
		decision.Rejected = append(decision.Rejected, "structured_boundary_exceeds_budget")
		return chunks
	}
	var modelBreaks []int
	reason := *modelFailure
	if reason == "" {
		modelBreaks, reason = sentenceModelBreaks(string(body), cfg.SentenceModelURL)
		if reason == "sat_unavailable_or_timeout" || reason == "sat_backend_error" {
			*modelFailure = reason
		}
	}
	if reason == "" {
		modelChunks, forced := autoWindows(body, header, limit, overlap, modelBreaks, false)
		if !forced {
			decision.Strategy = "sat"
			return modelChunks
		}
		reason = "sat_boundaries_exceed_budget"
	}
	decision.Rejected = append(decision.Rejected, "no_sentence_boundary_within_budget", reason)
	decision.Strategy = "legacy"
	fallback := cfg
	fallback.ChunkSize, fallback.ChunkOverlap = limit, overlap
	chunks = SplitText(string(body), fallback)
	for i := range chunks {
		chunks[i].ContextHeader = header
	}
	return chunks
}

func autoSentenceBreaks(body []rune) []int {
	var breaks []int
	for i, r := range body {
		switch r {
		case '\n', '。', '！', '？', '；', '!', '?', ';':
			breaks = append(breaks, i+1)
		case '.':
			if i+1 == len(body) || unicode.IsSpace(body[i+1]) {
				breaks = append(breaks, i+1)
			}
		}
	}
	return breaks
}

func autoFields(body []rune, signal string) []int {
	var breaks []int
	if signal == "worksheet_record" {
		text := string(body)
		lastByte, offset := 0, 0
		for _, m := range autoSheetField.FindAllStringIndex(text, -1) {
			offset += runeLen(text[lastByte : m[0]+1])
			lastByte = m[0] + 1
			breaks = append(breaks, offset)
		}
		return breaks
	}
	for i, r := range body {
		if r == '|' && i > 0 && body[i-1] != '\\' {
			breaks = append(breaks, i+1)
		}
	}
	return breaks
}

func autoWindows(body []rune, header string, limit, overlap int, breaks []int, wholeLines bool) ([]Chunk, bool) {
	return autoRankedWindows(body, header, limit, overlap, breaks, wholeLines, false, nil)
}

func sentenceAlignedWindows(body []rune, header string, limit, overlap int, breaks []int, scores map[int]float64) ([]Chunk, bool) {
	return autoRankedWindows(body, header, limit, overlap, breaks, false, true, scores)
}

func autoRankedWindows(body []rune, header string, limit, overlap int, breaks []int, wholeLines, strictSentences bool, scores map[int]float64) ([]Chunk, bool) {
	var chunks []Chunk
	forced := false
	minFill := max(1, limit/2)
	if wholeLines || strictSentences {
		minFill = 1
	}
	for start := 0; start < len(body); {
		end := min(start+limit, len(body))
		if end < len(body) {
			i := sort.SearchInts(breaks, end+1) - 1
			if i >= 0 && breaks[i] >= start+minFill {
				end = breaks[i]
				best := 0.0
				for j := i; len(scores) > 0 && j >= 0 && breaks[j] >= start+limit/2; j-- {
					if score := scores[breaks[j]]; score > best {
						end, best = breaks[j], score
					}
				}
			} else {
				forced = true
			}
		}
		if strings.TrimSpace(string(body[start:end])) != "" {
			chunks = append(chunks, Chunk{Content: string(body[start:end]), ContextHeader: header, Start: start, End: end})
		}
		if end == len(body) {
			break
		}
		next := max(start+1, end-overlap)
		if wholeLines {
			align := sort.SearchInts(breaks, next)
			nextLine := sort.SearchInts(breaks, end+1)
			nextLineEnd := len(body)
			if nextLine < len(breaks) {
				nextLineEnd = breaks[nextLine]
			}
			next = end
			// Carry only complete lines, and leave room for an entire new
			// line so overlap cannot shorten the next window to old content.
			if body[end-1] == '\n' && align < len(breaks) &&
				breaks[align] < end && nextLineEnd-breaks[align] <= limit {
				next = breaks[align]
			}
		} else if strictSentences {
			i := sort.SearchInts(breaks, next)
			nextSentence := sort.SearchInts(breaks, end+1)
			nextEnd := len(body)
			if nextSentence < len(breaks) {
				nextEnd = breaks[nextSentence]
			}
			next = end
			if i < len(breaks) && breaks[i] < end && nextEnd-breaks[i] <= limit {
				next = breaks[i]
			}
		} else if i := sort.SearchInts(breaks, next); i < len(breaks) && breaks[i] < end {
			next = breaks[i]
		} else if cutsLatinWord(body, next) {
			// Prefer the preceding sentence boundary if it can be carried
			// along with the next complete sentence within the chunk budget.
			i := sort.SearchInts(breaks, next) - 1
			following := sort.SearchInts(breaks, end+1)
			nextEnd := len(body)
			if following < len(breaks) {
				nextEnd = breaks[following]
			}
			if i >= 0 && breaks[i] > start && nextEnd-breaks[i] <= limit {
				next = breaks[i]
			} else {
				for next < end && cutsLatinWord(body, next) {
					next++
				}
			}
		}
		start = next
	}
	return chunks, forced
}

func cutsLatinWord(body []rune, position int) bool {
	return position > 0 && position < len(body) &&
		unicode.Is(unicode.Latin, body[position-1]) && unicode.Is(unicode.Latin, body[position])
}

func validateAuto(source []rune, chunks []Chunk, budget int) string {
	end := 0
	for _, c := range chunks {
		if c.Start < 0 || c.Start >= c.End || c.End > len(source) || c.End <= end ||
			!slices.Equal([]rune(c.Content), source[c.Start:c.End]) {
			return "invalid_source_offsets"
		}
		if c.Start > end && strings.TrimSpace(string(source[end:c.Start])) != "" {
			return "missing_source_text"
		}
		if runeLen(c.EmbeddingContent()) > budget {
			return "embedding_budget_exceeded"
		}
		end = c.End
	}
	if strings.TrimSpace(string(source[end:])) != "" {
		return "missing_source_text"
	}
	return ""
}

// groupAutoParents adds context windows around adjacent non-table children
// without cutting a table record or rerunning the model on the same content.
func groupAutoParents(text string, result *ParentChildResult, limit int) {
	source := []rune(text)
	for i := 0; i < len(result.Children); {
		first := result.Children[i]
		if first.ParentIndex >= 0 || first.AutoDecision.Strategy == "table_row" || first.AutoDecision.Strategy == "table" {
			i++
			continue
		}
		j := i + 1
		for j < len(result.Children) {
			next := result.Children[j]
			if next.ParentIndex >= 0 || next.AutoDecision.Strategy == "table_row" || next.AutoDecision.Strategy == "table" ||
				next.ContextHeader != first.ContextHeader || next.End-first.Start > limit {
				break
			}
			j++
		}
		if j > i+1 {
			end := result.Children[j-1].End
			parentIndex := len(result.Parents)
			result.Parents = append(result.Parents, Chunk{
				Content: string(source[first.Start:end]), Start: first.Start, End: end, Seq: parentIndex,
			})
			for k := i; k < j; k++ {
				result.Children[k].ParentIndex = parentIndex
			}
		}
		i = j
	}
}
