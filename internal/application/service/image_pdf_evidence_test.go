package service

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestPDFRankMapDropsInferredRelationships(t *testing.T) {
	ctx := context.Background()
	run := runContext{
		payload: &types.ImageMultimodalPayload{PDFFigureEvidence: &types.PDFFigureEvidence{
			Kind: "rank_map", ReviewReason: "map_spatial_rank_unverified",
			PrintedCallouts: map[string]string{"MA": "79", "DC": "20"},
		}},
		imageInfo: &types.ImageInfo{Caption: "Arizona: 85", OCRText: "Utah: 17"},
		out:       map[string]any{},
	}
	run.applyPDFFigureEvidence(ctx)
	require.NotContains(t, run.imageInfo.Caption, "Arizona")
	require.Contains(t, run.imageInfo.Caption, "MA (79)")
	require.Empty(t, run.imageInfo.OCRText)
	require.Equal(t, "map_spatial_rank_unverified", run.out["pdf_figure.review_reason"])
}

func TestPDFPackageNormalizationUsesOnlyCorroboratedSpelling(t *testing.T) {
	run := runContext{
		payload: &types.ImageMultimodalPayload{PDFFigureEvidence: &types.PDFFigureEvidence{
			Kind: "package_labels", CanonicalLabels: map[string]string{"T0-46": "TO-46"},
			ReviewReason: "package_label_unverified",
		}},
		imageInfo: &types.ImageInfo{Caption: "T0-46 and T0-92 with serial XT0-46."},
		out:       map[string]any{},
	}
	run.applyPDFFigureEvidence(context.Background())
	require.Equal(t, "TO-46 and T0-92 with serial XT0-46.", run.imageInfo.Caption)
	require.Equal(t, "package_label_unverified", run.out["pdf_figure.review_reason"])
}

func TestBoxedPDFPhotoRetriesDecorativeCaption(t *testing.T) {
	repo := &attrsChunkRepo{}
	svc := newAttrsTestService(&attrsFileService{body: testPNG(t)}, repo)
	fake := &attrsFakeVLM{}
	fake.reply = func(prompt string, _ int) (string, error) {
		switch {
		case strings.Contains(prompt, "real photograph without text"):
			return "A river flows past rocks and a steep canyon wall.", nil
		case strings.Contains(prompt, "OCR assistant"):
			return "No text content.", nil
		default:
			return "[decorative]", nil
		}
	}
	payload := &types.ImageMultimodalPayload{
		TenantID: 1, KnowledgeID: "k-1", KnowledgeBaseID: "kb-1",
		ImageURL: "local://img/0.png", ChunkID: "chunk-a", ImageSourceType: "pdf_text_layer",
		SourceLocators: types.SourceLocators{{Type: types.SourceLocatorPDF, Page: 6,
			BBox: []float64{0.1, 0.5, 0.9, 0.8}}},
	}
	out := runProcessImage(t, svc, payload, fake)
	require.Equal(t, "described", out["pdf_figure.description_retry"])
}

func TestPDFRankMapCaptionUsesVerifiedStateAndRegionLabels(t *testing.T) {
	state := verifiedRankMapText(&types.PDFFigureEvidence{
		MapLevel: "state",
		MappedRanks: map[string]types.PDFMappedRank{
			"AZ": {Rank: "17"},
			"UT": {Rank: "69"},
		},
		PrintedCallouts: map[string]string{"MA": "79"},
	})
	require.Contains(t, state, "AZ (17)")
	require.Contains(t, state, "UT (69)")
	require.Contains(t, state, "MA (79)")
	require.NotContains(t, state, "pending review")

	regions := verifiedRankMapText(&types.PDFFigureEvidence{
		MapLevel: "region", ReviewReason: "map_spatial_rank_unverified",
		MappedRanks:    map[string]types.PDFMappedRank{"05": {Rank: "22"}},
		TerritoryNames: map[string]string{"05": "Ohio", "06": "Tennessee"},
	})
	require.Contains(t, regions, "Ohio (22)")
	require.NotContains(t, regions, "Tennessee")
	require.Contains(t, regions, "pending review")
}
