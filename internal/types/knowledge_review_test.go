package types

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestShouldRequireDocumentReviewPolicies(t *testing.T) {
	clean := ParseQualityReport{Status: "completed", BlockCount: 3, CompletedBlocks: 3}
	pendingMultimodal := ParseQualityReport{
		Status: "partial", BlockCount: 3, CompletedBlocks: 2, UnresolvedBlocks: 1,
		CountsByKind:   map[string]int{"text": 2, "image": 1},
		CountsByStatus: map[string]int{BlockStatusCompleted: 2, BlockStatusPending: 1},
		Issues:         []ParseIssue{{Code: "multimodal_required", BlockID: "image-1"}},
	}
	manualReview := ParseQualityReport{
		Status: "manual_review", BlockCount: 2, CompletedBlocks: 1, UnresolvedBlocks: 1,
		CountsByStatus: map[string]int{BlockStatusCompleted: 1, BlockStatusManualReview: 1},
	}
	failedDoc := ParseQualityReport{Status: "failed"}

	req, _ := ShouldRequireDocumentReview("", clean, false)
	require.False(t, req, "default on_anomaly policy must auto-publish clean docs")

	req, _ = ShouldRequireDocumentReview(DocumentReviewPolicyOnAnomaly, pendingMultimodal, true)
	require.False(t, req, "pending multimodal images must not block before async multimodal runs")

	req, _ = ShouldRequireDocumentReview(DocumentReviewPolicyOnAnomaly, pendingMultimodal, false)
	require.True(t, req, "unresolved images after multimodal or with multimodal disabled must require review")

	req, _ = ShouldRequireDocumentReview(DocumentReviewPolicyOnAnomaly, manualReview, true)
	require.True(t, req)

	req, _ = ShouldRequireDocumentReview(DocumentReviewPolicyOnAnomaly, failedDoc, false)
	require.True(t, req)

	req, _ = ShouldRequireDocumentReview(DocumentReviewPolicyAlways, clean, false)
	require.True(t, req, "always policy holds even clean documents")

	req, _ = ShouldRequireDocumentReview(DocumentReviewPolicyNever, manualReview, false)
	require.False(t, req, "never policy must not hold documents")
}

func TestAutoReleaseDocumentReviewClearsPendingHoldAndPreservesHistory(t *testing.T) {
	k := &Knowledge{ID: "k1", FileHash: "src-hash"}
	refs := []ParseArtifactRef{{Kind: "parse_manifest", Path: "local://m1.json", SHA256: "sha-1"}}
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

	require.NoError(t, k.SubmitDocumentReviewAttempt(1, "sha-1", refs, now))
	require.True(t, k.IsDocumentReviewPending())

	refs2 := []ParseArtifactRef{{Kind: "parse_manifest", Path: "local://m2.json", SHA256: "sha-2"}}
	require.NoError(t, k.AutoReleaseDocumentReview(2, "sha-2", refs2, "passed quality gate", now.Add(time.Minute)))
	require.False(t, k.IsDocumentReviewPending())

	state, err := k.DocumentReviewState()
	require.NoError(t, err)
	require.Equal(t, DocumentReviewApproved, state.Status)
	require.Equal(t, DocumentReviewReleasePublished, state.ReleaseStatus)
	require.Equal(t, 2, state.Attempt)
	require.Len(t, state.History, 3)
	require.Equal(t, "auto_approved", state.History[2].Action)
}
