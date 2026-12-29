package docparser

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestNativeMarkdownDefaultRouteProjectsCommentsAndMapsOriginalRunes(t *testing.T) {
	original := "\ufeff# 中文🙂\r\n\r\n<!-- hidden English\r\n```\r\nsecret\r\n-->\r\n可见条件\r\n"
	expected := "\ufeff# 中文🙂\r\n\r\n\r\n\r\n\r\n\r\n可见条件\r\n"
	for _, ft := range []string{"md", "markdown", ".MD"} {
		t.Run(ft, func(t *testing.T) {
			reader, err := NewReader(context.Background(), "", ft, false, ReaderDeps{})
			require.NoError(t, err)
			result, err := reader.Read(context.Background(), &types.ReadRequest{FileType: ft, FileName: "source.md", FileContent: []byte(original)})
			require.NoError(t, err)
			require.Equal(t, expected, result.MarkdownContent)
			require.Equal(t, "1", result.Metadata["markdown_hidden_comment_blocks"])
			require.NotEmpty(t, result.SourceBlocks)
			projected := []rune(result.MarkdownContent)
			decodedOriginal := []rune(strings.TrimPrefix(original, "\ufeff"))
			for _, b := range result.SourceBlocks {
				require.Equal(t, "exact", b.Locator.Mapping)
				require.Equal(t, string(decodedOriginal[b.Locator.Start:b.Locator.End]), string(projected[b.Start:b.End]))
			}
		})
	}
}

func TestNativeMarkdownPreservesLiteralAndUncertainComments(t *testing.T) {
	cases := []string{
		"```html\n<!-- literal -->\n```\n",
		"~~~text\n<!-- literal -->\n~~~\n",
		"    <!-- indented code -->\n",
		"Inline `<!-- literal -->` content.\n",
		"Inline multi-line `code\ninside <!-- literal -->\nend` content.\n",
		"> ```html\n> <!-- literal -->\n> ```\n",
		"- example\n\n  <!-- nested marker -->\n",
		"<!-- unclosed\nretained document\n",
		"before <!-- inline marker --> after\n",
		"  <!-- indented HTML outside conservative policy -->\n",
	}
	for _, source := range cases {
		result := readVisibleMarkdown(source)
		require.Equal(t, source, result.MarkdownContent)
		require.Empty(t, result.Metadata)
	}
}

func TestNativeMarkdownDoesNotDeleteVisibleSuffixAndOtherFormats(t *testing.T) {
	result := readVisibleMarkdown("<!-- one -->Visible suffix\n\n<!-- two -->\n正文")
	require.Equal(t, "Visible suffix\n\n\n正文", result.MarkdownContent)
	require.Equal(t, "2", result.Metadata["markdown_hidden_comment_blocks"])
	source := "<!-- plain text is source content -->\n正文"
	reader := &SimpleFormatReader{}
	for _, ft := range []string{"txt", "text"} {
		result, err := reader.Read(context.Background(), &types.ReadRequest{FileType: ft, FileContent: []byte(source)})
		require.NoError(t, err)
		require.Equal(t, source, result.MarkdownContent)
	}
}
