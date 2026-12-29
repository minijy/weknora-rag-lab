package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseManifestFromMetadataRebuildsDishonestReport(t *testing.T) {
	manifest := DocumentParseManifest{
		SchemaVersion: "1.0",
		Blocks: []ParseBlock{
			{ID: "text-1", Kind: "text", Start: 0, End: 4, Status: BlockStatusCompleted, Route: "text"},
			{ID: "image-1", Kind: "image", Start: 4, End: 4, Status: BlockStatusPending, Route: "multimodal_classifier",
				Issues: []ParseIssue{{Code: "multimodal_required", Retryable: true, BlockID: "image-1"}}},
		},
		Report: ParseQualityReport{Status: "completed", Completeness: 1},
	}
	raw, err := json.Marshal(manifest)
	require.NoError(t, err)
	metadata := map[string]string{ParseManifestMetadataKey: string(raw), "title": "case"}

	got, err := ParseManifestFromMetadata(metadata)
	require.NoError(t, err)
	require.Equal(t, "partial", got.Report.Status)
	require.Equal(t, 1, got.Report.UnresolvedBlocks)
	require.Equal(t, []string{"image-1"}, got.RetryableBlockIDs())
	require.NotContains(t, metadata, ParseManifestMetadataKey)
	require.Equal(t, "case", metadata["title"])
}

func TestEnsureBasicParseManifestUsesRuneOffsets(t *testing.T) {
	result := &ReadResult{MarkdownContent: "第一条 内容\n\n第二段"}
	result.EnsureBasicParseManifest("case.txt", "txt", "builtin", 2)
	require.Len(t, result.ParseManifest.Blocks, 2)
	require.Equal(t, 0, result.ParseManifest.Blocks[0].Start)
	require.Equal(t, 6, result.ParseManifest.Blocks[0].End)
	require.Equal(t, 8, result.ParseManifest.Blocks[1].Start)
	require.Equal(t, 11, result.ParseManifest.Blocks[1].End)
}

func TestBasicParseManifestRetainsUnambiguousSourceLocation(t *testing.T) {
	result := &ReadResult{MarkdownContent: " 第一段 \n\n跨两个区域", SourceBlocks: []SourceBlock{
		{Start: 7, End: 9, Locator: SourceLocator{Type: SourceLocatorDocx, Block: 145}},
		{Start: 9, End: 12, Locator: SourceLocator{Type: SourceLocatorDocx, Block: 146}},
		{Start: 1, End: 4, Locator: SourceLocator{Type: SourceLocatorDocx, Block: 144, Quote: "第一段"}},
	}}
	result.EnsureBasicParseManifest("original.docx", "docx", "builtin", 1)
	require.Len(t, result.ParseManifest.Blocks, 2)
	require.Equal(t, map[string]interface{}{"type": SourceLocatorDocx, "block": float64(144)}, result.ParseManifest.Blocks[0].Locator)
	require.Empty(t, result.ParseManifest.Blocks[1].Locator)
	require.Equal(t, 7, result.SourceBlocks[0].Start)
	result.ParseManifest.Blocks[0].Locator = nil
	result.ParseManifest.Blocks[1].Locator = map[string]interface{}{"type": SourceLocatorDocx, "block": 200}
	result.EnsureBasicParseManifest("original.docx", "docx", "builtin", 2)
	require.Equal(t, float64(144), result.ParseManifest.Blocks[0].Locator["block"])
	require.Equal(t, 200, result.ParseManifest.Blocks[1].Locator["block"])
	require.Equal(t, 1, result.ParseManifest.Attempt)
}

func TestParseManifestRejectsDuplicateBlockIDs(t *testing.T) {
	manifest := DocumentParseManifest{Blocks: []ParseBlock{
		{ID: "same", Status: BlockStatusCompleted},
		{ID: "same", Status: BlockStatusCompleted},
	}}
	require.Error(t, manifest.Validate())
}
