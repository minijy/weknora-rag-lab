// chunk-eval exposes WeKnora's production splitter for reproducible offline evaluation.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Tencent/WeKnora/internal/infrastructure/chunker"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/types"
)

func main() {
	strategy := flag.String("strategy", "auto", "legacy, recursive, heuristic, heading or auto")
	size := flag.Int("size", 512, "chunk size in characters")
	overlap := flag.Int("overlap", 80, "overlap in characters")
	tableParents := flag.Bool("table-parents", false, "expose auto table parent references")
	parseFormat := flag.String("parse-format", "", "use the builtin text converter and print Markdown")
	flag.Parse()

	switch *strategy {
	case chunker.StrategyAuto, chunker.StrategyLegacy, chunker.StrategyRecursive,
		chunker.StrategyHeuristic, chunker.StrategyHeading:
	default:
		fail(fmt.Errorf("invalid strategy %q", *strategy))
	}
	if *size <= 0 || *overlap < 0 || *overlap >= *size {
		fail(fmt.Errorf("require 0 <= overlap < size"))
	}
	const maxInput = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, maxInput+1))
	if err != nil {
		fail(err)
	}
	if len(raw) > maxInput || strings.TrimSpace(string(raw)) == "" {
		fail(fmt.Errorf("expected non-empty input up to %d bytes", maxInput))
	}
	if *parseFormat != "" {
		switch *parseFormat {
		case "json", "md", "txt", "csv":
		default:
			fail(fmt.Errorf("unsupported evaluation input format %q", *parseFormat))
		}
		result, err := (&docparser.SimpleFormatReader{}).Read(context.Background(), &types.ReadRequest{
			FileType: *parseFormat, FileContent: raw,
		})
		if err != nil {
			fail(err)
		}
		fmt.Print(result.MarkdownContent)
		return
	}
	text := chunker.NormalizeLineEndings(string(raw))
	config := chunker.SplitterConfig{
		ChunkSize: *size, ChunkOverlap: *overlap, Strategy: *strategy,
		SentenceModelURL: os.Getenv("WEKNORA_SAT_URL"),
		SemanticModelURL: os.Getenv("WEKNORA_SEMANTIC_CHUNK_URL"),
	}
	type outputChunk struct {
		Start         int                   `json:"start"`
		End           int                   `json:"end"`
		Text          string                `json:"text"`
		EmbeddingText string                `json:"embedding_text"`
		Decision      *chunker.AutoDecision `json:"decision,omitempty"`
		Parent        *int                  `json:"parent_index,omitempty"`
	}
	var result []outputChunk
	add := func(c chunker.Chunk, parent *int) {
		if strings.TrimSpace(c.Content) == "" {
			return
		}
		result = append(result, outputChunk{c.Start, c.End, c.Content, c.EmbeddingContent(), c.AutoDecision, parent})
	}
	type parentSpan struct {
		Start int `json:"start"`
		End   int `json:"end"`
	}
	var parents []parentSpan
	var tier chunker.StrategyTier
	if *tableParents && *strategy == chunker.StrategyAuto {
		grouped := chunker.SplitAutoWithTableParents(text, config)
		tier = chunker.TierAuto
		for _, p := range grouped.Parents {
			parents = append(parents, parentSpan{p.Start, p.End})
		}
		for _, child := range grouped.Children {
			var parent *int
			if child.ParentIndex >= 0 {
				parent = &child.ParentIndex
			}
			add(child.Chunk, parent)
		}
	} else {
		chunks, details := chunker.SplitWithDiagnostics(text, config)
		tier = details.SelectedTier
		for _, c := range chunks {
			add(c, nil)
		}
	}
	if err := json.NewEncoder(os.Stdout).Encode(struct {
		Tier    chunker.StrategyTier `json:"tier"`
		Chunks  []outputChunk        `json:"chunks"`
		Parents []parentSpan         `json:"table_parents,omitempty"`
	}{tier, result, parents}); err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
