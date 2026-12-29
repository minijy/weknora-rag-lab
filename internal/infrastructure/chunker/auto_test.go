package chunker

import (
	"strings"
	"testing"
)

func TestAutoCompactsHeaderBeforeSplittingFittingProse(t *testing.T) {
	heading := "# " + strings.Repeat("Additional background ", 8) + "Statutory conditions"
	sentence := "(n) Standard of proof; " + strings.Repeat("Each condition remains part of the same test, ", 9) + "including substantial injury."
	text := heading + "\n\n" + sentence + " Public policy may also be considered. " + strings.Repeat("It is evidence only. ", 5)
	chunks := splitAuto(text, SplitterConfig{Strategy: "auto", ChunkSize: 512, ChunkOverlap: 80})
	for _, child := range chunks.Children {
		if strings.Contains(child.Content, sentence) {
			if runeLen(child.Content)+runeLen(child.ContextHeader)+2 > 512 {
				t.Fatalf("chunk exceeds budget: %+v", child.Chunk)
			}
			if !strings.Contains(child.ContextHeader, "Statutory conditions") {
				t.Fatalf("lost nearest section context: %q", child.ContextHeader)
			}
			return
		}
	}
	t.Fatal("full provision did not survive chunking")
}

func TestAutoProseOverlapCarriesCompletePrecedingSentence(t *testing.T) {
	first := strings.Repeat("firstword ", 16) + "end. "
	second := strings.Repeat("readerword ", 15) + "end. "
	third := strings.Repeat("snapshot ", 22) + "end."
	body := []rune(first + second + third)
	chunks, forced := autoWindows(body, "", 512, 80, autoSentenceBreaks(body), false)
	if forced || len(chunks) != 2 {
		t.Fatalf("unexpected windows: %+v", chunks)
	}
	if !strings.HasPrefix(strings.TrimSpace(chunks[1].Content), second) || !strings.Contains(chunks[1].Content, third) {
		t.Fatalf("lost preceding sentence: %+v", chunks[1])
	}
	if reason := validateAuto(body, chunks, 512); reason != "" {
		t.Fatalf("invalid budget or offsets: %s", reason)
	}
}

func TestAutoCutsFencedCodeAtWholeLines(t *testing.T) {
	text := "```yaml\n" + strings.Repeat("  key: "+strings.Repeat("甲", 65)+"\n", 4) + "```\n"
	runes := []rune(text)
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 100, ChunkOverlap: 20}
	chunks := autoChildren(SplitAutoWithTableParents(text, cfg))
	if len(chunks) != 4 || validateAuto(runes, chunks, cfg.ChunkSize) != "" {
		t.Fatalf("unexpected code chunks: %+v", chunks)
	}
	for i, chunk := range chunks {
		if chunk.AutoDecision.Strategy != "literal" || len(chunk.AutoDecision.Rejected) != 0 ||
			(i > 0 && (chunk.Start != chunks[i-1].End || runes[chunk.Start-1] != '\n')) {
			t.Fatalf("code cut within a line: %+v", chunk)
		}
	}
}

func TestAutoIncludesJSONFieldPathWithoutChangingSource(t *testing.T) {
	text := "```json\n{\n  \"$defs\": {\n    \"a/b~c\": {\n      \"description\": \"" +
		strings.Repeat("测试数据", 38) + "\"\n    }\n  }\n}\n```\n\n```yaml\nkey: other\n```\n"
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 150, ChunkOverlap: 30}
	chunks := autoChildren(SplitAutoWithTableParents(text, cfg))
	if reason := validateAuto([]rune(text), chunks, cfg.ChunkSize); reason != "" {
		t.Fatalf("source or budget changed: %s", reason)
	}
	found := false
	for _, chunk := range chunks {
		if strings.Contains(chunk.Content, "测试数据") {
			if chunk.AutoDecision.Signal != "json_field_path" ||
				!strings.Contains(chunk.ContextHeader, "/$defs/a~1b~0c") {
				t.Fatalf("missing field path in %+v", chunk)
			}
			found = true
		}
		if strings.Contains(chunk.Content, "key: other") && chunk.AutoDecision.Signal != "fenced_code" {
			t.Fatalf("JSON context crossed into a YAML fence: %+v", chunk)
		}
	}
	if !found {
		t.Fatal("missing JSON text")
	}
}

func TestAutoKeepsSpecificationModelAndColumnLabels(t *testing.T) {
	text := "| PARAMETER | TEST CONDITIONS | LM35A / TYP | LM35A / TESTED LIMIT | LM35CA / TYP | LM35CA / TESTED LIMIT | UNIT |\n" +
		"| --- | --- | --- | --- | --- | --- | --- |\n" +
		"| Accuracy | 25°C | ±0.2 | ±0.5 | ±0.2 | ±0.5 | °C |\n"
	chunks := autoChildren(SplitAutoWithTableParents(text, SplitterConfig{
		Strategy: StrategyAuto, ChunkSize: 512, ChunkOverlap: 80,
	}))
	for _, chunk := range chunks {
		if chunk.AutoDecision.Strategy != "table_row" {
			continue
		}
		for _, term := range []string{"TEST CONDITIONS", "LM35A, LM35CA: TYP, TESTED LIMIT", "UNIT"} {
			if !strings.Contains(chunk.ContextHeader, term) {
				t.Fatalf("missing %q in row context: %s", term, chunk.ContextHeader)
			}
		}
		return
	}
	t.Fatal("missing table row")
}

func TestAutoRoutesMixedSourceAndKeepsLongTableRow(t *testing.T) {
	row := "| A-12 | " + strings.Repeat("复合字段有完整来源", 48) + " | 最终备注 |\n"
	text := "# 处理要求\n第一条 负责人核对原件。\n\n| 事项 | 要求 | 备注 |\n| --- | --- | --- |\n" +
		row + "| B-13 | 普通事项 | 简短 |\n\n```md\n# 这个标题在代码内\n```\n"
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 140, ChunkOverlap: 25}
	result := SplitAutoWithTableParents(text, cfg)
	chunks := autoChildren(result)
	if reason := validateAuto([]rune(text), chunks, cfg.ChunkSize); reason != "" {
		t.Fatalf("invalid output: %s", reason)
	}
	if len(result.Parents) != 1 || result.Parents[0].Content != row {
		t.Fatalf("expected full original row as parent, got %+v", result.Parents)
	}
	foundArticle, foundLiteral, linked := false, false, 0
	for _, chunk := range result.Children {
		switch chunk.AutoDecision.Signal {
		case "legal_article":
			foundArticle = true
		case "fenced_code":
			foundLiteral = true
		}
		if chunk.ParentIndex == 0 {
			linked++
			if chunk.AutoDecision.Strategy != "table_row" || chunk.ContextHeader == "" {
				t.Fatalf("expected linked table row with context: %+v", chunk)
			}
		}
	}
	if !foundArticle || !foundLiteral || linked < 2 {
		t.Fatalf("missing strategy or parent links: %+v", result)
	}
}

func TestAutoRecordsSentenceFallbackAndEnforcesHardBudget(t *testing.T) {
	text := strings.Repeat("没有标点的长段落", 160)
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 128, ChunkOverlap: 16}
	chunks := Split(text, cfg)
	if reason := validateAuto([]rune(text), chunks, cfg.ChunkSize); reason != "" {
		t.Fatalf("invalid fallback: %s", reason)
	}
	if len(chunks) <= 1 {
		t.Fatal("expected multiple bounded chunks")
	}
	for _, chunk := range chunks {
		decision := chunk.AutoDecision
		if decision == nil || (decision.Strategy != "legacy" && decision.Strategy != "bounded_window") ||
			!strings.Contains(strings.Join(decision.Rejected, " "), "sat_unconfigured") {
			t.Fatalf("missing fallback trace: %+v", decision)
		}
	}
}

func TestAutoWideTableKeepsRowKeyAndRelevantColumnLabels(t *testing.T) {
	labels := []string{"Document number", "US Treasury securities cash account lower adjustment", "Notes and qualifications for reader", "Final eligible amount"}
	values := []string{"ABC-321", "14.25", strings.Repeat(`literal \| text `, 60), "719.04"}
	line := func(cells []string) string { return "| " + strings.Join(cells, " | ") + " |\n" }
	text := line(labels) + line([]string{"---", "---", "---", "---"}) + line(values)
	const budget = 256
	result := SplitAutoWithTableParents(text, SplitterConfig{Strategy: StrategyAuto, ChunkSize: budget, ChunkOverlap: 32})
	if reason := validateAuto([]rune(text), autoChildren(result), budget); reason != "" {
		t.Fatalf("invalid source offsets or budget: %s", reason)
	}
	for _, row := range result.Children {
		if strings.Contains(row.Content, "719.04") {
			if !strings.Contains(row.ContextHeader, "ABC-321") || !strings.Contains(row.ContextHeader, "Final eligible amount") || row.ParentIndex < 0 {
				t.Fatalf("missing final value scope: %+v", row)
			}
			return
		}
	}
	t.Fatal("final amount was not found")
}

func TestAutoOnlyConsultsSaTForLongProseWithoutRuleBoundaries(t *testing.T) {
	long := strings.Repeat("无标点的连续正文", 80)
	for _, tc := range []struct {
		name, text, strategy string
	}{
		{"long article", "第一条 " + long, "structure"},
		{"long section", "# 合同附件\n" + long, "structure"},
		{"long table row", "| 事项 | 内容 |\n| --- | --- |\n| 编号 | " + long + " |\n", "table_row"},
		{"long code", "```text\n" + long + "\n```", "literal"},
		{"short prose", "没有标点的短段落", "paragraph"},
		{"long prose with rule boundaries", strings.Repeat("处理文书时应当核对版本和签名。", 50), "paragraph"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// If the splitter consults SaT, this intentionally invalid endpoint
			// leaves a recognizable rejection without making a network request.
			cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 128, ChunkOverlap: 16, SentenceModelURL: "unconfigured://sat"}
			chunks := Split(tc.text, cfg)
			if reason := validateAuto([]rune(tc.text), chunks, cfg.ChunkSize); reason != "" {
				t.Fatal(reason)
			}
			found := false
			for _, chunk := range chunks {
				if chunk.AutoDecision == nil {
					t.Fatal("missing auto decision")
				}
				found = found || chunk.AutoDecision.Strategy == tc.strategy
				if strings.Contains(strings.Join(chunk.AutoDecision.Rejected, " "), "sat_") {
					t.Fatalf("unexpected SaT consultation: %+v", chunk.AutoDecision)
				}
			}
			if !found {
				t.Fatalf("expected %q route", tc.strategy)
			}
		})
	}
}

func TestAutoReturnsToProseAfterClosedFence(t *testing.T) {
	for _, ending := range []string{"\n", "\r\n"} {
		text := strings.Join([]string{"```abnf", "entry = TOKEN", "```", "## Cache behaviour", "Subsequent prose.", ""}, ending)
		chunks := Split(text, SplitterConfig{Strategy: StrategyAuto, ChunkSize: 160})
		if len(chunks) != 2 || chunks[0].AutoDecision.Strategy != "literal" ||
			chunks[1].AutoDecision.Signal != "markdown_heading" || !strings.Contains(chunks[1].Content, "Subsequent prose.") {
			t.Fatalf("closed fence captured the following prose (%q): %+v", ending, chunks)
		}
	}
}

func TestAutoRecognizesArticleAndSectionWithoutWhitespace(t *testing.T) {
	text := "第一章总则\n第一条为规范申报，应核对凭证。\n第二条收发货人自行申报。\n"
	chunks := Split(text, SplitterConfig{Strategy: StrategyAuto, ChunkSize: 160})
	if len(chunks) != 3 || chunks[0].AutoDecision.Signal != "legal_section" ||
		chunks[1].AutoDecision.Signal != "legal_article" || chunks[2].AutoDecision.Signal != "legal_article" ||
		!strings.Contains(chunks[1].ContextHeader, "第一条") || !strings.Contains(chunks[2].ContextHeader, "第二条") {
		t.Fatalf("expected separately addressable sections and clauses: %+v", chunks)
	}
}

func TestAutoLongTwoColumnRowKeepsBothLabelsAndOneRowParent(t *testing.T) {
	left := strings.Repeat("First treatment paragraph. ", 28)
	right := strings.Repeat("Control treatment paragraph. ", 28)
	row := "| " + left + " | " + right + " |\n"
	text := "| First treatment | Control treatment |\n| --- | --- |\n" + row
	result := SplitAutoWithTableParents(text, SplitterConfig{ChunkSize: 256, ChunkOverlap: 32})
	if reason := validateAuto([]rune(text), autoChildren(result), 256); reason != "" {
		t.Fatal(reason)
	}
	if len(result.Parents) != 1 || result.Parents[0].Content != row {
		t.Fatalf("expected one parent matching the original row: %+v", result.Parents)
	}
	labels := make(map[string]bool)
	for _, child := range result.Children {
		if child.ParentIndex < 0 {
			continue
		}
		if !strings.Contains(child.ContextHeader, "Source line 3") {
			t.Fatalf("child lost row scope: %+v", child)
		}
		for _, label := range []string{"First treatment", "Control treatment"} {
			if strings.Contains(child.ContextHeader, label) {
				labels[label] = true
			}
		}
	}
	if len(labels) != 2 {
		t.Fatalf("missing projected column label: %v", labels)
	}
}

func TestAutoWorksheetContinuationUsesColumnName(t *testing.T) {
	content := "A: Item ID,B: Inspection Notes,C: Result\n" +
		"A: 27,B: " + strings.Repeat("Review the inspection notes. ", 35) + ",C: Approved\n"
	result := SplitAutoWithTableParents(content, SplitterConfig{ChunkSize: 256, ChunkOverlap: 32})
	if reason := validateAuto([]rune(content), autoChildren(result), 256); reason != "" {
		t.Fatal(reason)
	}
	if len(result.Parents) != 1 {
		t.Fatalf("expected one worksheet parent, got %d", len(result.Parents))
	}
	for _, child := range result.Children {
		if child.ParentIndex < 0 {
			continue
		}
		if !strings.Contains(child.ContextHeader, "Record: A: 27") {
			t.Fatalf("missing record key: %q", child.ContextHeader)
		}
		if strings.Contains(child.Content, "Review") && !strings.Contains(child.ContextHeader, "Inspection Notes") {
			t.Fatalf("missing column name on cell continuation: %q", child.ContextHeader)
		}
		if strings.Contains(child.Content, "Approved") && !strings.Contains(child.ContextHeader, "Result") {
			t.Fatalf("missing result column name: %q", child.ContextHeader)
		}
	}
}

func TestAutoWorksheetKeepsNamedRecordKeyAndTierInEveryRowFragment(t *testing.T) {
	content := "A: 类别,B: 序号,C: 依据,D: 裁量阶次,E: 条件,F: 处罚标准\n" +
		"A: 妨碍行政执法,B: 183,C: " + strings.Repeat("行政部门应核查文书并复核原始记录。", 36) +
		",D: 一般,E: 责令改正比例在10%以上50%以下,F: 罚款8000元以上14000元以下\n"
	result := SplitAutoWithTableParents(content, SplitterConfig{ChunkSize: 256, ChunkOverlap: 32})
	if reason := validateAuto([]rune(content), autoChildren(result), 256); reason != "" {
		t.Fatal(reason)
	}
	if len(result.Parents) != 1 {
		t.Fatalf("expected one worksheet parent, got %d", len(result.Parents))
	}
	for _, child := range result.Children {
		if child.ParentIndex >= 0 && !strings.Contains(child.ContextHeader, "Record: B: 183 | 裁量阶次: 一般") {
			t.Fatalf("row fragment without record and tier: %q", child.ContextHeader)
		}
	}
}

func TestAutoWorksheetKeepsWrappedLabelsAndSubjectOnDetachedPenaltyCells(t *testing.T) {
	const subject = "未取得药品生产许可证从事药品生产"
	const outcome = "罚货值金额25.5倍以上30倍以下"
	content := "A: 序号,B: 违法行为,C: 依据,D: 裁量\n阶次,E: 适用条件,F: 处罚标准\n" +
		"A: 1,B: " + subject + ",C: " + strings.Repeat("行政执法部门应核查原始证据并保存记录。", 48) +
		"\n第一百一十九条 仍应保留证据。,D: 从重,E: 原料来源不明,F: " + outcome + "\n"
	result := SplitAutoWithTableParents(content, SplitterConfig{ChunkSize: 512, ChunkOverlap: 80})
	if reason := validateAuto([]rune(content), autoChildren(result), 512); reason != "" {
		t.Fatal(reason)
	}
	for _, child := range result.Children {
		if child.ParentIndex < 0 || !strings.Contains(child.Content, outcome) {
			continue
		}
		if strings.Contains(child.Content, subject) {
			t.Fatal("fixture did not separate the penalty cell from the subject cell")
		}
		for _, required := range []string{subject, "Record: A: 1", "裁量阶次: 从重", "F: 处罚标准"} {
			if !strings.Contains(child.ContextHeader, required) {
				t.Errorf("missing %q from %q", required, child.ContextHeader)
			}
		}
		return
	}
	t.Fatal("expected a traceable chunk with the detached penalty cell")
}

func TestAutoForcedWindowsRecoverNextSentenceBoundary(t *testing.T) {
	const evidence = "The supplier must notify the buyer immediately."
	prefix := strings.Repeat("prepended words ", 9) + ". "
	body := []rune(prefix + evidence + " " + strings.Repeat("following material ", 12))
	chunks, forced := autoWindows(body, "", 120, 32, autoSentenceBreaks(body), false)
	if !forced {
		t.Fatal("expected a forced window before the requested clause")
	}
	if reason := validateAuto(body, chunks, 120); reason != "" {
		t.Fatal(reason)
	}
	for _, chunk := range chunks {
		if strings.Contains(chunk.Content, evidence) {
			return
		}
	}
	t.Fatalf("no complete excerpt for the requested clause: %+v", chunks)
}

func TestAutoPreservesDocketScopeAcrossCompiledDecisions(t *testing.T) {
	first := "深（光）劳监罚（2025）D0007号"
	second := "深（光）劳监罚〔2025〕D0008号"
	const secondPayment = "罚款自收到本行政处罚决定书之日起十五日内缴纳。"
	text := "行政处罚决定书\n" + first + "\n" + strings.Repeat("前一份决定书的送达信息。", 26) +
		"罚款金额为20000元。\n\n行政处罚决定书\n" + second + "\n" +
		strings.Repeat("后一份决定书的送达信息。", 26) + secondPayment
	result := Split(text, SplitterConfig{Strategy: StrategyAuto, ChunkSize: 160, ChunkOverlap: 18})
	if reason := validateAuto([]rune(text), result, 160); reason != "" {
		t.Fatal(reason)
	}
	var paymentCount int
	for _, chunk := range result {
		if strings.Contains(chunk.Content, secondPayment) {
			paymentCount++
			if chunk.ContextHeader != second {
				t.Fatalf("payment cites a different decision: %q", chunk.ContextHeader)
			}
		}
	}
	if paymentCount == 0 {
		t.Fatal("missing complete payment clause")
	}
}
