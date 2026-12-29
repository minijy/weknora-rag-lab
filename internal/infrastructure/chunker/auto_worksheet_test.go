package chunker

import (
	"reflect"
	"strings"
	"testing"
)

func TestAutoUsesPhysicalWorksheetRowsWhenCellsWrap(t *testing.T) {
	rows := []string{
		"A: 附件一\n",
		"A: 序\n号,B: 主项名称,D: 法律依据,E: 违法\n程度,F: 违法情节,G: 处罚裁量标准\n",
		"A: 1,B: \n未按规定设置收费站,D: " + strings.Repeat("关于设施设置和使用管理的规定。", 40) +
			",E: 一般,F: 首次发现并立即改正,G: 罚款下限为五万元。\n",
		"A: 1,B: \n未按规定设置收费站,D: " + strings.Repeat("关于设施设置和使用管理的规定。", 40) +
			",E: 特别\n严重,F: 发生重大事故,G: 罚款下限为十五万元。\n",
	}
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 512, ChunkOverlap: 80}
	var text strings.Builder
	var physical []WorksheetRow
	n := 0
	for i, row := range rows {
		end := n + runeLen(row)
		physical = append(physical, WorksheetRow{Start: n, End: end, Sheet: "收费公路", Number: i + 3})
		text.WriteString(row)
		n = end
	}
	result := SplitAutoWithWorksheetRows(text.String(), cfg, physical)
	if reason := validateAuto([]rune(text.String()), autoChildren(result), cfg.ChunkSize); reason != "" {
		t.Fatalf("invalid physical worksheet chunks: %s", reason)
	}
	for _, child := range result.Children {
		withinRow := false
		for _, row := range physical {
			withinRow = withinRow || child.Start >= row.Start && child.End <= row.End
		}
		if !withinRow {
			t.Fatalf("chunk crosses a worksheet row: %+v", child)
		}
	}
	if len(result.Parents) != 2 {
		t.Fatalf("expected a parent for each long worksheet row, got %d", len(result.Parents))
	}
	for i, phrase := range []string{"五万元", "十五万元"} {
		want := physical[i+2]
		found := false
		for _, child := range result.Children {
			if child.Start < want.Start || child.End > want.End || !strings.Contains(child.Content, phrase) {
				continue
			}
			header := child.ContextHeader
			if !strings.Contains(header, "未按规定设置收费站") || !strings.Contains(header, "处罚裁量标准") {
				t.Fatalf("amount lost record or column context: %+v", child)
			}
			found = true
		}
		if !found {
			t.Fatalf("did not find amount %q in physical row %d", phrase, want.Number)
		}
	}
}

func TestAutoKeepsInferredWorksheetChunksWhenPhysicalRowsAgree(t *testing.T) {
	header := "A: 序号,B: 事项名称,C: 裁量阶次,D: 处罚\n"
	record := "A: 1,B: 首项,C: 一般,D: 罚款\n"
	text := header + record
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 128, ChunkOverlap: 12}
	physical := []WorksheetRow{
		{Start: 0, End: runeLen(header), Sheet: "Sheet", Number: 1},
		{Start: runeLen(header), End: runeLen(text), Sheet: "Sheet", Number: 2},
	}
	inferred := SplitAutoWithTableParents(text, cfg)
	if actual := SplitAutoWithWorksheetRows(text, cfg, physical); !reflect.DeepEqual(inferred, actual) {
		t.Fatalf("matching parser rows changed already aligned worksheet chunks: %+v", actual)
	}
	physical[1].Start++
	if actual := SplitAutoWithWorksheetRows(text, cfg, physical); !reflect.DeepEqual(inferred, actual) {
		t.Fatalf("uncovered source text must fall back to the inferred chunks: %+v", actual)
	}
}

func TestAutoRepairsOnlyMisalignedWorksheetRecords(t *testing.T) {
	labels := "A: 序号,B: 事项名称,C: 裁量阶次,D: 处罚\n"
	stable := "A: 1,B: 保证遵守期限,C: 一般,D: 罚款\n"
	wrapped := "A: 2,B: \n保证核验履行,C: 重大,D: 罚款\n"
	text := labels + stable + wrapped
	rows := []WorksheetRow{
		{Start: 0, End: runeLen(labels), Sheet: "Sheet", Number: 1},
		{Start: runeLen(labels), End: runeLen(labels + stable), Sheet: "Sheet", Number: 2},
		{Start: runeLen(labels + stable), End: runeLen(text), Sheet: "Sheet", Number: 3},
	}
	source := []rune(text)
	inferred := autoBlocks(source)
	blocks := alignWorksheetBlocks(source, inferred, worksheetBlocks(source, rows))
	if len(blocks) != len(rows) || blocks[1] != inferred[1] {
		t.Fatalf("the aligned row should keep its inferred strategy and context: %+v", blocks)
	}
	if row := blocks[2]; !row.sourceRow || row.start != rows[2].Start ||
		row.end != rows[2].End || row.signal != "worksheet_record" {
		t.Fatalf("the wrapped row should use the verified range: %+v", row)
	}
}
