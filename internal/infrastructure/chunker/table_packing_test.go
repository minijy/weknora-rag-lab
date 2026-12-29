package chunker

import (
	"fmt"
	"strings"
	"testing"
)

func TestSmallTablesKeepCompleteSource(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		for _, finalNewline := range []bool{true, false} {
			table := strings.Join([]string{"| 套餐 | 每月价格 | 存储GB |", "| --- | --- | --- |", "| A | 49 CNY | 10 |", "| B | 129 CNY | 100 |"}, newline)
			if finalNewline {
				table += newline
			}
			text := "# 产品\n\n" + table
			cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 512, ChunkOverlap: 80}
			chunks := autoChildren(SplitAutoWithTableParents(text, cfg))
			if reason := validateAuto([]rune(text), chunks, 512); reason != "" {
				t.Fatal(reason)
			}
			found := 0
			for _, c := range chunks {
				if c.AutoDecision.Strategy == "table" {
					found++
					if c.Content != table {
						t.Fatalf("split or modified small table: %q", c.Content)
					}
				}
				if c.AutoDecision.Strategy == "table_header" {
					t.Fatal("isolated header")
				}
			}
			if found != 1 {
				t.Fatalf("got %d complete tables", found)
			}
		}
	}
}

func TestLargeTablesRepeatFullHeaderAndKeepRows(t *testing.T) {
	// Header exceeds the normal prose breadcrumb allowance (budget/4).
	header := "| Product identifier | Monthly price in CNY | Storage capacity in GB |\n| --- | --- | --- |\n"
	var rows []string
	for i := 0; i < 20; i++ {
		rows = append(rows, fmt.Sprintf("| P-%02d | %d | %d |\n", i, i+49, i+10))
	}
	text := header + strings.Join(rows, "")
	cfg := SplitterConfig{Strategy: StrategyAuto, ChunkSize: 180, ChunkOverlap: 32}
	chunks := autoChildren(SplitAutoWithTableParents(text, cfg))
	if reason := validateAuto([]rune(text), chunks, cfg.ChunkSize); reason != "" {
		t.Fatal(reason)
	}
	if len(chunks) < 2 {
		t.Fatal("expected multiple bounded fragments")
	}
	for i, c := range chunks {
		if !strings.HasPrefix(c.EmbeddingContent(), strings.TrimSpace(header)) {
			t.Fatalf("fragment %d lost complete header: %+v", i, c)
		}
		if !strings.Contains(c.Content, "P-") {
			t.Fatalf("fragment %d contains no data row", i)
		}
		if c.Start > 0 && []rune(text)[c.Start-1] != '\n' {
			t.Fatal("cut within a row")
		}
	}
	for _, row := range rows {
		count := 0
		for _, c := range chunks {
			if strings.Contains(c.Content, row) {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("row missing, split or duplicated: %q (%d)", row, count)
		}
	}
}

func TestTablePackingDoesNotCrossSourcesOrTouchProse(t *testing.T) {
	first := "| Code | Value |\n| --- | --- |\n| A | 12 |\n"
	second := "| Name | City |\n| --- | --- |\n| B | 北京 |\n"
	text := "# Intro\nNormal paragraph.\n\n" + first + "\nUnchanged paragraph.\n\n" + second + "\n```text\n" + first + "```\n"
	blocks := autoBlocks([]rune(text))
	packed := packMarkdownTables([]rune(text), blocks, 512)
	for _, b := range blocks {
		if b.kind == "table_header" || b.kind == "table_row" {
			continue
		}
		found := false
		for _, p := range packed {
			if b == p {
				found = true
			}
		}
		if !found {
			t.Fatalf("non-table block changed: %+v", b)
		}
	}
	var tables []string
	for _, b := range packed {
		if b.kind == "table" {
			tables = append(tables, string([]rune(text)[b.start:b.end]))
		}
	}
	if len(tables) != 2 || tables[0] != first || tables[1] != second {
		t.Fatalf("tables crossed boundaries: %q", tables)
	}
}
