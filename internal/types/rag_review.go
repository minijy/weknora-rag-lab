package types

import "time"

// RAGReview stores only encrypted held content. Ordinary message APIs never load it.
type RAGReview struct {
	ID           string     `json:"id" gorm:"primaryKey"`
	TenantID     uint64     `json:"tenant_id"`
	SessionID    string     `json:"session_id"`
	MessageID    string     `json:"message_id"`
	Surface      string     `json:"surface"`
	Reason       string     `json:"reason"`
	Status       string     `json:"status"`
	Excerpt      string     `json:"excerpt"`
	Payload      string     `json:"-"`
	ReviewerID   string     `json:"reviewer_id"`
	DecisionNote string     `json:"decision_note"`
	CreatedAt    time.Time  `json:"created_at"`
	DecidedAt    *time.Time `json:"decided_at"`
}

func (RAGReview) TableName() string { return "rag_answer_reviews" }

type RAGReviewPayload struct {
	Text       string     `json:"text"`
	References References `json:"references"`
}
type RAGReviewDetail struct {
	RAGReview
	RAGReviewPayload
}

// Replacement may remove unsafe wording, but cannot add unreviewed source references.
type RAGReviewDecision struct {
	Decision    string  `json:"decision"`
	Note        string  `json:"note"`
	Replacement *string `json:"replacement,omitempty"`
}
