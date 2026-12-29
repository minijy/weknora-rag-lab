package service

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	cp "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func reviewFixture(t *testing.T) (*RAGReviewService, context.Context, *types.RAGReview) {
	t.Helper()
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "review.db")+"?_busy_timeout=5000&_journal_mode=WAL"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.AuditLog{}))
	migration, err := os.ReadFile("../../../migrations/sqlite/000058_rag_answer_reviews.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "reviewer")
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleAdmin)
	require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Create(&types.Session{ID: "session", TenantID: 1}).Error)
	require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Create(&types.Message{ID: "answer", SessionID: "session", Role: "assistant", Content: "", UpdatedAt: time.Now()}).Error)
	s := NewRAGReviewService(db)
	require.NoError(t, s.Hold(ctx, "session", "answer", "output", "sensitive_information", "Contact [REDACTED]", "Contact author@example.org. [1]", types.References{&types.SearchResult{ID: "chunk-a", KnowledgeID: "doc-a", Content: "The official contact is author@example.org."}}))
	require.NoError(t, db.Model(&types.Message{}).Where("id = ?", "answer").Updates(map[string]interface{}{"content": cp.ErrGuardrailReview.Error(), "is_completed": true}).Error)
	rows, err := s.List(ctx, "pending", 25, 0)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	return s, ctx, &rows[0]
}
func TestRAGReviewPublishPersistsWithReferencesAndAudit(t *testing.T) {
	s, ctx, row := reviewFixture(t)
	var stored types.RAGReview
	require.NoError(t, s.db.First(&stored).Error)
	require.NotContains(t, stored.Payload, "author@example.org")
	require.Contains(t, stored.Payload, "enc:v1:")
	// Simulate process restart before inspection and publication.
	s = NewRAGReviewService(s.db)
	detail, err := s.Detail(ctx, row.ID)
	require.NoError(t, err)
	require.Contains(t, detail.Text, "author@example.org")
	require.Equal(t, "chunk-a", detail.References[0].ID)
	_, err = s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Verified answer against the source."})
	require.NoError(t, err)
	var msg types.Message
	require.NoError(t, s.db.Where("id = ?", "answer").First(&msg).Error)
	require.Equal(t, detail.Text, msg.Content)
	require.Equal(t, "chunk-a", msg.KnowledgeReferences[0].ID)
	require.True(t, msg.IsCompleted)
	_, err = s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Retry"})
	require.ErrorIs(t, err, ErrRAGReviewConflict)
	var events []types.AuditLog
	require.NoError(t, s.db.Find(&events).Error)
	require.Len(t, events, 3)
	for _, evt := range events {
		require.NotContains(t, string(evt.Details), "author@example.org")
	}
}
func TestRAGReviewRejectAndTenantIsolation(t *testing.T) {
	s, ctx, row := reviewFixture(t)
	foreign := context.WithValue(ctx, types.TenantIDContextKey, uint64(2))
	_, err := s.Detail(foreign, row.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = s.Decide(foreign, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Wrong space"})
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	viewer := context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
	_, err = s.List(viewer, "pending", 25, 0)
	require.ErrorIs(t, err, ErrRAGReviewForbidden)
	_, err = s.Detail(viewer, row.ID)
	require.ErrorIs(t, err, ErrRAGReviewForbidden)
	_, err = s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "reject", Note: "Unsafe claim"})
	require.NoError(t, err)
	var msg types.Message
	require.NoError(t, s.db.First(&msg).Error)
	require.Equal(t, RAGReviewRejectedMessage, msg.Content)
}
func TestRAGReviewDoesNotOverwriteChangedOrDeletedAnswer(t *testing.T) {
	for _, change := range []string{"edited", "deleted", "running"} {
		t.Run(change, func(t *testing.T) {
			s, ctx, row := reviewFixture(t)
			switch change {
			case "edited":
				require.NoError(t, s.db.Model(&types.Message{}).Where("id = ?", "answer").Update("content", "Newer answer").Error)
			case "deleted":
				require.NoError(t, s.db.Delete(&types.Session{}, "id = ?", "session").Error)
			case "running":
				require.NoError(t, s.db.Model(&types.Message{}).Where("id = ?", "answer").Update("is_completed", false).Error)
			}
			_, err := s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Reviewed"})
			require.Error(t, err)
			rows, err := s.List(ctx, "pending", 25, 0)
			require.NoError(t, err)
			require.Len(t, rows, 1)
		})
	}
}
func TestRAGReviewConcurrentDecisionsPublishOnce(t *testing.T) {
	s, ctx, row := reviewFixture(t)
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Checked"})
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	require.Equal(t, 1, successes)
	var count int64
	require.NoError(t, s.db.Model(&types.AuditLog{}).Where("action = ?", "rag.review_approved").Count(&count).Error)
	require.EqualValues(t, 1, count)
}
func TestRAGReviewInputNeedsHumanAnswerAndKey(t *testing.T) {
	s, ctx, row := reviewFixture(t)
	require.NoError(t, s.db.Model(&types.RAGReview{}).Where("id = ?", row.ID).Update("surface", "input").Error)
	require.NoError(t, s.db.Model(&types.Message{}).Where("id = ?", "answer").Update("content", apperrors.NewBadRequestError(cp.ErrGuardrailReview.Error()).Error()).Error)
	_, err := s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Reviewed"})
	require.ErrorIs(t, err, ErrRAGReviewInvalid)
	answer := "Please use the official support form."
	_, err = s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Replaced unsafe input with guidance", Replacement: &answer})
	require.NoError(t, err)
	var msg types.Message
	require.NoError(t, s.db.First(&msg).Error)
	require.Equal(t, answer, msg.Content)
	require.Empty(t, msg.KnowledgeReferences)
	t.Setenv("SYSTEM_AES_KEY", "")
	err = s.Hold(ctx, "session", "answer", "output", "possible_bias", "excerpt", "held text", nil)
	require.Error(t, err)
}
func TestRAGReviewAuditFailureRollsBackPublication(t *testing.T) {
	s, ctx, row := reviewFixture(t)
	require.NoError(t, s.db.Migrator().DropTable(&types.AuditLog{}))
	_, err := s.Decide(ctx, row.ID, types.RAGReviewDecision{Decision: "approve", Note: "Reviewed"})
	require.Error(t, err)
	var msg types.Message
	require.NoError(t, s.db.First(&msg).Error)
	require.Equal(t, cp.ErrGuardrailReview.Error(), msg.Content)
	var record types.RAGReview
	require.NoError(t, s.db.First(&record).Error)
	require.Equal(t, "pending", record.Status)
}
