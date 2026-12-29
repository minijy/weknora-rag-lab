package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	chatpipeline "github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const RAGReviewRejectedMessage = "The answer was not published after human review. / 人工审核未通过，答案未发布。"

var ErrRAGReviewForbidden = errors.New("workspace administrator required")
var ErrRAGReviewConflict = errors.New("review already decided, answer changed, or generation still running")
var ErrRAGReviewInvalid = errors.New("invalid review decision")

// RAGReviewService keeps the decision, publication and audit event in one DB transaction.
type RAGReviewService struct{ db *gorm.DB }

func NewRAGReviewService(db *gorm.DB) *RAGReviewService { return &RAGReviewService{db: db} }

func reviewScope(ctx context.Context) (uint64, string, error) {
	tenant, ok := types.TenantIDFromContext(ctx)
	caller := types.CallerFromContext(ctx)
	user := caller.UserID
	if !ok || tenant == 0 || caller.TenantID != tenant || user == "" || !caller.Role.HasPermission(types.TenantRoleAdmin) {
		return 0, "", ErrRAGReviewForbidden
	}
	if _, ok := types.TenantAPIKeyScopeFromContext(ctx); ok {
		return 0, "", ErrRAGReviewForbidden
	}
	return tenant, user, nil
}
func reviewAudit(tx *gorm.DB, tenant uint64, actor, id, action string) error {
	return tx.Create(&types.AuditLog{TenantID: tenant, ActorUserID: actor, Action: types.AuditAction(action), TargetType: "rag_review", TargetID: id, Outcome: types.AuditOutcomeSuccess, Details: types.JSON(`{}`)}).Error
}

// Hold fails closed when encryption is unavailable. Raw answers never enter audit logs.
func (s *RAGReviewService) Hold(ctx context.Context, sessionID, messageID, surface, reason, excerpt, text string, refs types.References) error {
	tenant, ok := types.TenantIDFromContext(ctx)
	if !ok || tenant == 0 || messageID == "" || (surface != "input" && surface != "output") {
		return ErrRAGReviewInvalid
	}
	key := utils.GetAESKey()
	if key == nil {
		return utils.ErrEncryptedDataMissingKey
	}
	raw, err := json.Marshal(types.RAGReviewPayload{Text: text, References: refs})
	if err != nil {
		return err
	}
	payload, err := utils.EncryptAESGCMAlways(string(raw), key)
	if err != nil {
		return err
	}
	actor, _ := types.UserIDFromContext(ctx)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var session types.Session
		if err := tx.Where("id = ? AND tenant_id = ?", sessionID, tenant).First(&session).Error; err != nil {
			return err
		}
		var msg types.Message
		if err := tx.Where("id = ? AND session_id = ? AND role = ?", messageID, sessionID, "assistant").First(&msg).Error; err != nil {
			return err
		}
		record := types.RAGReview{ID: uuid.NewString(), TenantID: tenant, SessionID: sessionID, MessageID: messageID, Surface: surface, Reason: reason, Status: "pending", Excerpt: excerpt, Payload: payload, CreatedAt: time.Now()}
		result := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&record)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			return ErrRAGReviewConflict
		}
		return reviewAudit(tx, tenant, actor, record.ID, "rag.review_requested")
	})
}
func (s *RAGReviewService) List(ctx context.Context, status string, limit, offset int) ([]types.RAGReview, error) {
	tenant, _, err := reviewScope(ctx)
	if err != nil {
		return nil, err
	}
	if status != "pending" && status != "approved" && status != "rejected" {
		return nil, ErrRAGReviewInvalid
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	if offset < 0 {
		offset = 0
	}
	rows := []types.RAGReview{}
	err = s.db.WithContext(ctx).Select("id, tenant_id, session_id, message_id, surface, reason, status, excerpt, reviewer_id, decision_note, created_at, decided_at").Where("tenant_id = ? AND status = ?", tenant, status).Order("created_at DESC, id DESC").Limit(limit).Offset(offset).Find(&rows).Error
	return rows, err
}
func decodeReview(record types.RAGReview) (*types.RAGReviewDetail, error) {
	key := utils.GetAESKey()
	if key == nil {
		return nil, utils.ErrEncryptedDataMissingKey
	}
	raw, err := utils.DecryptAESGCM(record.Payload, key)
	if err != nil {
		return nil, err
	}
	detail := &types.RAGReviewDetail{RAGReview: record}
	err = json.Unmarshal([]byte(raw), &detail.RAGReviewPayload)
	return detail, err
}
func (s *RAGReviewService) Detail(ctx context.Context, id string) (*types.RAGReviewDetail, error) {
	tenant, actor, err := reviewScope(ctx)
	if err != nil {
		return nil, err
	}
	var detail *types.RAGReviewDetail
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var record types.RAGReview
		if err := tx.Where("tenant_id = ? AND id = ?", tenant, id).First(&record).Error; err != nil {
			return err
		}
		var err error
		detail, err = decodeReview(record)
		if err != nil {
			return err
		}
		return reviewAudit(tx, tenant, actor, id, "rag.review_inspected")
	})
	return detail, err
}
func (s *RAGReviewService) Decide(ctx context.Context, id string, decision types.RAGReviewDecision) (*types.RAGReview, error) {
	tenant, actor, err := reviewScope(ctx)
	if err != nil {
		return nil, err
	}
	if (decision.Decision != "approve" && decision.Decision != "reject") || strings.TrimSpace(decision.Note) == "" || len([]rune(decision.Note)) > 2000 {
		return nil, ErrRAGReviewInvalid
	}
	var record types.RAGReview
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND id = ?", tenant, id).First(&record).Error; err != nil {
			return err
		}
		if record.Status != "pending" {
			return ErrRAGReviewConflict
		}
		next := "rejected"
		if decision.Decision == "approve" {
			next = "approved"
		}
		now := time.Now()
		// Claim exactly once before publishing. Any later error rolls this back too.
		result := tx.Model(&types.RAGReview{}).Where("tenant_id = ? AND id = ? AND status = ?", tenant, id, "pending").Updates(map[string]interface{}{"status": next, "reviewer_id": actor, "decision_note": decision.Note, "decided_at": now})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrRAGReviewConflict
		}
		if next == "approved" {
			detail, err := decodeReview(record)
			if err != nil {
				return err
			}
			answer := detail.Text
			refs := detail.References
			if decision.Replacement != nil {
				answer = *decision.Replacement
			}
			// An input review contains a question, not an answer. It requires a human-authored answer.
			if record.Surface == "input" {
				if decision.Replacement == nil {
					return ErrRAGReviewInvalid
				}
				refs = nil
			}
			if strings.TrimSpace(answer) == "" || len(answer) > 1024*1024 {
				return ErrRAGReviewInvalid
			}
			var session types.Session
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ? AND tenant_id = ?", record.SessionID, tenant).First(&session).Error; err != nil {
				return err
			}
			var msg types.Message
			if err := tx.Where("id = ? AND session_id = ? AND role = ?", record.MessageID, record.SessionID, "assistant").First(&msg).Error; err != nil {
				return err
			}
			expected := chatpipeline.ErrGuardrailReview.Error()
			if record.Surface == "input" {
				expected = apperrors.NewBadRequestError(expected).Error()
			}
			if !msg.IsCompleted || msg.Content != expected {
				return ErrRAGReviewConflict
			}
			result = tx.Model(&types.Message{}).Where("id = ? AND session_id = ? AND content = ? AND updated_at = ? AND is_completed = ?", msg.ID, msg.SessionID, msg.Content, msg.UpdatedAt, true).Updates(map[string]interface{}{"content": answer, "knowledge_references": refs, "is_fallback": false, "updated_at": now})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return ErrRAGReviewConflict
			}
		}
		if next == "rejected" {
			var msg types.Message
			err := tx.Where("id = ? AND session_id = ? AND role = ?", record.MessageID, record.SessionID, "assistant").First(&msg).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			expected := chatpipeline.ErrGuardrailReview.Error()
			if record.Surface == "input" {
				expected = apperrors.NewBadRequestError(expected).Error()
			}
			if err == nil && msg.Content == expected {
				if !msg.IsCompleted {
					return ErrRAGReviewConflict
				}
				result := tx.Model(&types.Message{}).Where("id = ? AND session_id = ? AND content = ? AND updated_at = ?", msg.ID, msg.SessionID, msg.Content, msg.UpdatedAt).Updates(map[string]interface{}{"content": RAGReviewRejectedMessage, "updated_at": now, "is_fallback": true, "knowledge_references": types.References{}})
				if result.Error != nil {
					return result.Error
				}
				if result.RowsAffected != 1 {
					return ErrRAGReviewConflict
				}
			}
		}
		if err := reviewAudit(tx, tenant, actor, id, "rag.review_"+next); err != nil {
			return err
		}
		record.Status = next
		record.ReviewerID = actor
		record.DecisionNote = decision.Note
		record.DecidedAt = &now
		return nil
	})
	return &record, err
}
