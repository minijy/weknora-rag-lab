package service

import (
	"encoding/json"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestApplyMultimodalResolutionIsIdempotent(t *testing.T) {
	state := &types.KnowledgeParseArtifactState{
		Report: types.ParseQualityReport{
			Status: "partial", BlockCount: 4, CompletedBlocks: 2, UnresolvedBlocks: 2,
			CountsByKind: map[string]int{"text": 2, "image": 2},
			CountsByStatus: map[string]int{
				types.BlockStatusCompleted: 2,
				types.BlockStatusPending:   2,
			},
			Issues: []types.ParseIssue{
				{Code: "multimodal_required", BlockID: "image-1"},
				{Code: "multimodal_required", BlockID: "image-2"},
			},
		},
	}

	applyMultimodalResolution(state, 1, 5, 2)
	require.Equal(t, 3, state.Report.CompletedBlocks)
	require.Equal(t, 1, state.Report.UnresolvedBlocks)
	require.InDelta(t, 0.75, state.Report.Completeness, 0.001)
	require.Equal(t, 1, state.MultimodalResolvedBlocks)
	require.Equal(t, 5, state.FinalDocument.ChunkCount)

	// A duplicate post-process delivery sees the same resolved parent and must
	// not count it twice.
	applyMultimodalResolution(state, 1, 5, 2)
	require.Equal(t, 3, state.Report.CompletedBlocks)
	require.Equal(t, 1, state.Report.UnresolvedBlocks)

	applyMultimodalResolution(state, 2, 6, 3)
	require.Equal(t, "completed", state.Report.Status)
	require.Equal(t, 4, state.Report.CompletedBlocks)
	require.Zero(t, state.Report.UnresolvedBlocks)
	require.Empty(t, state.Report.Issues)
	require.Equal(t, "knowledge_chunks", state.FinalDocument.Representation)
}

func TestMultimodalResolutionUsesImagesNotSharedParent(t *testing.T) {
	regions := []types.ParseBlock{}
	for i, id := range []string{"image-a", "image-b", "image-c"} {
		regions = append(regions, types.ParseBlock{ID: id, Kind: "image", Status: types.BlockStatusPending, Locator: map[string]interface{}{"type": "pdf", "page": 3, "bbox": []float64{.1, float64(i) * .2, .9, float64(i)*.2 + .1}}})
	}
	state := &types.KnowledgeParseArtifactState{Report: types.ParseQualityReport{Status: "partial", BlockCount: 57, CompletedBlocks: 54, UnresolvedBlocks: 3, CountsByKind: map[string]int{"image": 3, "text": 54}, CountsByStatus: map[string]int{"completed": 54, "pending": 3}, Issues: []types.ParseIssue{{Code: "multimodal_required", BlockID: "image-a"}, {Code: "multimodal_required", BlockID: "image-b"}, {Code: "multimodal_required", BlockID: "image-c"}}}}
	chunks := []*types.Chunk{}
	for _, y := range []float64{0, .2, .2} {
		chunks = append(chunks, &types.Chunk{ParentChunkID: "same-parent", Content: "actual OCR", ChunkType: types.ChunkTypeImageOCR, SourceLocators: types.SourceLocators{{Type: "pdf", Page: 3, BBox: []float64{.1, y, .9, y + .1}, SourceHash: "source"}}})
	}
	for n := 0; n < 2; n++ {
		resolved := applyMultimodalRegionResolution(state, regions, chunks, "source", true)
		require.Len(t, resolved, 2)
		require.Equal(t, 56, state.Report.CompletedBlocks)
		require.Equal(t, 1, state.Report.UnresolvedBlocks)
		require.Len(t, state.Report.Issues, 1)
		require.Equal(t, "image-c", state.Report.Issues[0].BlockID)
		require.Equal(t, "image_processing_unresolved", state.Report.Issues[0].Code)
	}
}

func TestMultimodalRegionResolutionRejectsUnverifiedEvidence(t *testing.T) {
	for _, tc := range []struct {
		name      string
		hash      string
		box       []float64
		content   string
		duplicate bool
	}{
		{"stale source", "old", []float64{.1, .2, .9, .4}, "OCR", false},
		{"unversioned source", "", []float64{.1, .2, .9, .4}, "OCR", false},
		{"page only", "source", nil, "OCR", false},
		{"empty output", "source", []float64{.1, .2, .9, .4}, " ", false},
		{"ambiguous region", "source", []float64{.1, .2, .9, .4}, "OCR", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			regions := []types.ParseBlock{{ID: "img", Kind: "image", Status: types.BlockStatusPending, Locator: map[string]interface{}{"type": "pdf", "page": 3, "bbox": []float64{.1, .2, .9, .4}}}}
			if tc.duplicate {
				b := regions[0]
				b.ID = "other"
				regions = append(regions, b)
			}
			state := &types.KnowledgeParseArtifactState{Report: types.ParseQualityReport{BlockCount: len(regions), UnresolvedBlocks: len(regions), CountsByStatus: map[string]int{"pending": len(regions)}}}
			chunks := []*types.Chunk{{Content: tc.content, ChunkType: types.ChunkTypeImageOCR, SourceLocators: types.SourceLocators{{Type: "pdf", Page: 3, BBox: tc.box, SourceHash: tc.hash}}}}
			require.Empty(t, applyMultimodalRegionResolution(state, regions, chunks, "source", true))
			require.Zero(t, state.Report.CompletedBlocks)
			require.Equal(t, len(regions), state.Report.UnresolvedBlocks)
		})
	}
}

func TestStoredImageOCRProjectionDoesNotBorrowOrChangeParserText(t *testing.T) {
	blocks := []types.ParseBlock{{ID: "image", Kind: "image", Text: "![original](image.jpg)", Start: 5, End: 34, Locator: map[string]interface{}{"type": "pdf", "page": 12, "bbox": []float64{.1, .2, .9, .8}}}}
	ocr := &types.Chunk{ChunkType: types.ChunkTypeImageOCR, Content: "NOTICE ARTICLE Il", SourceLocators: types.SourceLocators{{Type: "pdf", Page: 12, BBox: []float64{.1, .2, .9, .8}, SourceHash: "current"}}}
	stale := *ocr
	stale.Content = "wrong version"
	stale.SourceLocators = types.SourceLocators{{Type: "pdf", Page: 12, BBox: []float64{.1, .2, .9, .8}, SourceHash: "old"}}
	attachStoredImageOCR(blocks, []*types.Chunk{ocr, ocr, &stale}, "current")
	require.Equal(t, "NOTICE ARTICLE Il", blocks[0].Attributes["ocr_text"])
	require.Equal(t, "![original](image.jpg)", blocks[0].Text)
	require.Equal(t, 5, blocks[0].Start)
	// Captions, ambiguous geometry, and contradictory alternatives cannot become OCR.
	conflicting := *ocr
	conflicting.Content = "NOTICE ARTICLE 11"
	blocks[0].Attributes = nil
	attachStoredImageOCR(blocks, []*types.Chunk{ocr, &conflicting}, "current")
	require.Nil(t, blocks[0].Attributes)
}

func TestStoredChartCoordinatesSurviveJSONAndProjection(t *testing.T) {
	info := types.ImageInfo{OCRText: "123", OCRRegions: []types.OCRTextRegion{{ID: "ocr-0", Text: "123", BBox: []float64{.1, .2, .3, .4}, Score: .95}}, ChartRelations: []types.ChartRelation{{ValueID: "ocr-0", Status: "needs_review"}}}
	raw, err := json.Marshal([]types.ImageInfo{info})
	require.NoError(t, err)
	blocks := []types.ParseBlock{{ID: "figure", Kind: "image", Locator: map[string]interface{}{"type": "pdf", "page": 3, "bbox": []float64{.1, .2, .9, .8}}}}
	ch := &types.Chunk{Content: "123", ChunkType: types.ChunkTypeImageOCR, ImageInfo: string(raw), SourceLocators: types.SourceLocators{{Type: "pdf", Page: 3, BBox: []float64{.1, .2, .9, .8}, SourceHash: "same"}}}
	attachStoredImageOCR(blocks, []*types.Chunk{ch}, "same")
	require.Equal(t, info.OCRRegions, blocks[0].Attributes["ocr_regions"])
	require.Equal(t, info.ChartRelations, blocks[0].Attributes["chart_relations"])
	require.Equal(t, "needs_review", blocks[0].Attributes["chart_review_status"])
}
