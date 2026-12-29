package service

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/infrastructure/chunker"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestNativeMarkdownProjectedSourceSurvivesIngestionNormalization(t *testing.T) {
	source := "# 标题\r\n\r\n<!-- hidden translation\r\nnot evidence\r\n-->\r\n必须先取得书面同意。\r\n"
	reader, err := docparser.NewReader(context.Background(), "", "md", false, docparser.ReaderDeps{})
	require.NoError(t, err)
	result, err := reader.Read(context.Background(), &types.ReadRequest{FileType: "md", FileContent: []byte(source)})
	require.NoError(t, err)
	count := len(result.SourceBlocks)
	attachStructureBlocks(context.Background(), "md", []byte(source), result)
	require.Len(t, result.SourceBlocks, count, "original mappings must not be replaced by shortened offsets")
	final := chunker.NormalizeLineEndings(result.MarkdownContent)
	index := buildSourceIndex(result.MarkdownContent, result.SourceBlocks, final, nil)
	require.NotNil(t, index)
	byteStart := strings.Index(final, "必须")
	start := len([]rune(final[:byteStart]))
	end := start + len([]rune("必须先取得书面同意。"))
	locs := index.Locators(start, end)
	require.NotEmpty(t, locs)
	for _, loc := range locs {
		require.Equal(t, "exact", loc.Mapping)
		require.False(t, loc.Partial)
		require.Contains(t, string([]rune(source)[loc.Start:loc.End]), loc.Quote)
		require.NotContains(t, loc.Quote, "not evidence")
	}
}
