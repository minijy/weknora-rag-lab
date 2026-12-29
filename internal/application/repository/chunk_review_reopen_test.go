package repository

import (
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestCorrectedDraftReopensReviewWithoutPublishing(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}))
	k := &types.Knowledge{ID: "doc", TenantID: 1, ParseStatus: types.ParseStatusCompleted, EnableStatus: "disabled"}
	now := time.Now()
	hash := strings.Repeat("a", 64)
	require.NoError(t, k.SubmitDocumentReviewAttempt(1, hash, nil, now))
	require.NoError(t, k.ApplyDocumentReviewDecision(1, hash, types.DocumentReviewChangesRequired, "reviewer", "figure incomplete", now))
	require.NoError(t, db.Create(k).Error)
	require.NoError(t, db.Transaction(func(tx *gorm.DB) error {
		return advanceReviewDraft(tx, &types.Chunk{ID: "part", TenantID: 1, KnowledgeID: k.ID, LastEditorID: "editor"}, &types.ChunkRevision{CreatedAt: now})
	}))
	var got types.Knowledge
	require.NoError(t, db.First(&got, "id = ?", k.ID).Error)
	state, err := got.DocumentReviewState()
	require.NoError(t, err)
	require.Equal(t, types.DocumentReviewPending, state.Status)
	require.Equal(t, 1, state.DraftRevision)
	require.Equal(t, "disabled", got.EnableStatus)
	require.Equal(t, types.DocumentReviewReleaseBlocked, state.ReleaseStatus)
	require.Empty(t, state.ReviewerID)
	require.Nil(t, state.ReviewedAt)
	require.Equal(t, "changes_required", state.History[len(state.History)-2].Action)
	require.Equal(t, "draft_edited", state.History[len(state.History)-1].Action)
	require.NoError(t, got.ApplyDocumentReviewDecision(1, hash, types.DocumentReviewApproved, "reviewer", "corrected figure checked", now))
}
