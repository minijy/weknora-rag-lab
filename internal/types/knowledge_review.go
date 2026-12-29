package types

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// KnowledgeReviewMetadataKey stores the review workflow alongside the
// knowledge row. Review history is append-only; the current decision is a
// materialized snapshot for queue filtering and future UI/API consumers.
const KnowledgeReviewMetadataKey = "_document_review_v1"

const (
	DocumentReviewPending           = "pending"
	DocumentReviewApproved          = "approved"
	DocumentReviewRejected          = "rejected"
	DocumentReviewChangesRequired   = "changes_required"
	DocumentReviewSuperseded        = "superseded"
	DocumentReviewReleaseBlocked    = "blocked"
	DocumentReviewReleasePublishing = "publishing"
	DocumentReviewReleasePublished  = "published"
	DocumentReviewReleaseFailed     = "failed"

	// Document review policies.
	DocumentReviewPolicyOnAnomaly = "on_anomaly"
	DocumentReviewPolicyAlways    = "always"
	DocumentReviewPolicyNever     = "never"
)

// NormalizeReviewPolicy canonicalizes a KB/upload review policy, defaulting to
// "on_anomaly" when omitted or unrecognized.
func NormalizeReviewPolicy(policy string) string {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case DocumentReviewPolicyAlways:
		return DocumentReviewPolicyAlways
	case DocumentReviewPolicyNever:
		return DocumentReviewPolicyNever
	case "", DocumentReviewPolicyOnAnomaly:
		return DocumentReviewPolicyOnAnomaly
	default:
		return DocumentReviewPolicyOnAnomaly
	}
}

// ShouldRequireDocumentReview decides whether a parsed document must be held
// from the retrieval index for human review under the configured policy.
//
// When multimodalPending is true (image multimodal tasks are queued to run
// asynchronously), "partial" reports whose only unresolved blocks are pending
// image blocks are allowed to proceed so clean documents with images are not
// blocked unnecessarily before multimodal finishes.
func ShouldRequireDocumentReview(policy string, report ParseQualityReport, multimodalPending bool) (bool, string) {
	switch NormalizeReviewPolicy(policy) {
	case DocumentReviewPolicyNever:
		return false, ""
	case DocumentReviewPolicyAlways:
		return true, "knowledge base requires human review for every document"
	}

	switch report.Status {
	case "manual_review":
		return true, "parse manifest flagged regions for manual review"
	case "failed":
		return true, "document parsing failed quality gate"
	case "partial":
		if multimodalPending && hasOnlyPendingMultimodalBlocks(report) {
			return false, ""
		}
		return true, "document contains unresolved or failed parse regions"
	default:
		if report.UnresolvedBlocks > 0 {
			if multimodalPending && hasOnlyPendingMultimodalBlocks(report) {
				return false, ""
			}
			return true, "document contains unresolved parse regions"
		}
		return false, ""
	}
}

func hasOnlyPendingMultimodalBlocks(report ParseQualityReport) bool {
	if report.UnresolvedBlocks <= 0 {
		return false
	}
	if report.CountsByStatus[BlockStatusManualReview] > 0 ||
		report.CountsByStatus[BlockStatusFailed] > 0 ||
		report.CountsByStatus[BlockStatusRetryable] > 0 {
		return false
	}
	pending := report.CountsByStatus[BlockStatusPending]
	if pending != report.UnresolvedBlocks {
		return false
	}
	for _, issue := range report.Issues {
		if issue.Code != "" && issue.Code != "multimodal_required" {
			return false
		}
	}
	return report.CountsByKind["image"] >= pending
}

// KnowledgeReviewState identifies the exact parse attempt and artifacts a
// reviewer is expected to inspect. A reparse supersedes the old review and
// creates a new pending record, preventing approval of stale output.
type KnowledgeReviewState struct {
	SchemaVersion   string                 `json:"schema_version"`
	Status          string                 `json:"status"`
	ReleaseLanguage string                 `json:"release_language,omitempty"`
	ReleaseStatus   string                 `json:"release_status,omitempty"`
	DraftRevision   int                    `json:"draft_revision,omitempty"`
	Attempt         int                    `json:"attempt"`
	ManifestSHA256  string                 `json:"manifest_sha256,omitempty"`
	SourceSHA256    string                 `json:"source_sha256,omitempty"`
	ArtifactRefs    []ParseArtifactRef     `json:"artifact_refs,omitempty"`
	SubmittedAt     time.Time              `json:"submitted_at"`
	ReviewedAt      *time.Time             `json:"reviewed_at,omitempty"`
	ReviewerID      string                 `json:"reviewer_id,omitempty"`
	DecisionReason  string                 `json:"decision_reason,omitempty"`
	History         []KnowledgeReviewEvent `json:"history"`
}

// KnowledgeReviewEvent records a system or reviewer action in order. It is
// intentionally stored with the current snapshot so review decisions remain
// auditable even before a dedicated review UI exists.
type KnowledgeReviewEvent struct {
	Action        string    `json:"action"`
	ActorType     string    `json:"actor_type"`
	ActorID       string    `json:"actor_id,omitempty"`
	Attempt       int       `json:"attempt"`
	DraftRevision int       `json:"draft_revision,omitempty"`
	ChunkID       string    `json:"chunk_id,omitempty"`
	Reason        string    `json:"reason,omitempty"`
	OccurredAt    time.Time `json:"occurred_at"`
}

// DocumentReviewState reads the persisted review snapshot, if one exists.
func (k *Knowledge) DocumentReviewState() (*KnowledgeReviewState, error) {
	if k == nil || len(k.Metadata) == 0 {
		return nil, nil
	}
	metadata, err := k.Metadata.Map()
	if err != nil {
		return nil, err
	}
	raw, ok := metadata[KnowledgeReviewMetadataKey]
	if !ok || raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}
	var state KnowledgeReviewState
	if err := json.Unmarshal(encoded, &state); err != nil {
		return nil, err
	}
	return &state, nil
}

// SetDocumentReviewState persists the review snapshot without disturbing
// user metadata, parser settings, or parse artifact references.
func (k *Knowledge) SetDocumentReviewState(state *KnowledgeReviewState) error {
	if k == nil {
		return nil
	}
	metadata, err := k.Metadata.Map()
	if err != nil {
		return err
	}
	if metadata == nil {
		metadata = make(map[string]interface{})
	}
	if state == nil {
		delete(metadata, KnowledgeReviewMetadataKey)
	} else {
		encoded, err := json.Marshal(state)
		if err != nil {
			return err
		}
		var value interface{}
		if err := json.Unmarshal(encoded, &value); err != nil {
			return err
		}
		metadata[KnowledgeReviewMetadataKey] = value
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		return err
	}
	k.Metadata = JSON(encoded)
	return nil
}

// SubmitDocumentReviewAttempt opens a review item for the current parse
// attempt. Repeated delivery of the same attempt is idempotent; a newer parse
// invalidates any earlier approval and keeps its decision in the history.
func (k *Knowledge) SubmitDocumentReviewAttempt(attempt int, manifestSHA256 string, artifacts []ParseArtifactRef, now time.Time) error {
	if attempt <= 0 {
		return errors.New("review attempt must be positive")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	state, err := k.DocumentReviewState()
	if err != nil {
		return err
	}
	if state != nil && state.Attempt == attempt && state.ManifestSHA256 == manifestSHA256 {
		return nil
	}
	if state == nil {
		state = &KnowledgeReviewState{SchemaVersion: "1.0"}
	}
	if state.Attempt > 0 {
		state.History = append(state.History, KnowledgeReviewEvent{
			Action: "superseded", ActorType: "system", Attempt: state.Attempt,
			Reason: "a newer parse attempt produced new artifacts", OccurredAt: now.UTC(),
		})
	}
	state.Status = DocumentReviewPending
	state.ReleaseLanguage = ""
	state.ReleaseStatus = DocumentReviewReleaseBlocked
	state.Attempt = attempt
	state.DraftRevision = 0
	state.ManifestSHA256 = manifestSHA256
	state.SourceSHA256 = k.FileHash
	state.ArtifactRefs = append([]ParseArtifactRef(nil), artifacts...)
	state.SubmittedAt = now.UTC()
	state.ReviewedAt = nil
	state.ReviewerID = ""
	state.DecisionReason = ""
	state.History = append(state.History, KnowledgeReviewEvent{
		Action: "submitted", ActorType: "system", Attempt: attempt, OccurredAt: now.UTC(),
	})
	return k.SetDocumentReviewState(state)
}

// ApplyDocumentReviewDecision records a human decision only for the exact
// attempt and manifest the reviewer inspected. This prevents stale approvals
// from racing with a reparse.
func (k *Knowledge) ApplyDocumentReviewDecision(
	attempt int,
	manifestSHA256 string,
	decision string,
	reviewerID string,
	reason string,
	now time.Time,
) error {
	if k == nil {
		return errors.New("knowledge is nil")
	}
	if attempt <= 0 || reviewerID == "" {
		return errors.New("attempt and reviewer are required")
	}
	if decision != DocumentReviewApproved && decision != DocumentReviewRejected && decision != DocumentReviewChangesRequired {
		return errors.New("invalid document review decision")
	}
	if strings.TrimSpace(reason) == "" {
		return errors.New("a decision reason is required")
	}
	state, err := k.DocumentReviewState()
	if err != nil {
		return err
	}
	if state == nil || state.Status == DocumentReviewSuperseded || state.Attempt != attempt ||
		state.ManifestSHA256 == "" || state.ManifestSHA256 != manifestSHA256 {
		return errors.New("review target is stale or does not match the current parse artifacts")
	}
	if state.Status != DocumentReviewPending && state.Status != decision {
		return errors.New("review is already closed with a different decision")
	}
	if state.Status == decision && state.ReviewerID == reviewerID && state.DecisionReason == reason {
		if decision == DocumentReviewApproved {
			state.ReleaseStatus = DocumentReviewReleasePublishing
			return k.SetDocumentReviewState(state)
		}
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	state.Status = decision
	state.ReleaseStatus = DocumentReviewReleaseBlocked
	if decision == DocumentReviewApproved {
		state.ReleaseStatus = DocumentReviewReleasePublishing
	}
	state.ReviewerID = reviewerID
	state.DecisionReason = reason
	reviewedAt := now.UTC()
	state.ReviewedAt = &reviewedAt
	state.History = append(state.History, KnowledgeReviewEvent{
		Action: decision, ActorType: "user", ActorID: reviewerID,
		Attempt: attempt, DraftRevision: state.DraftRevision, Reason: reason, OccurredAt: reviewedAt,
	})
	return k.SetDocumentReviewState(state)
}

// IsDocumentReviewPending reports whether generated output must remain outside
// the retrievable index until a human approves it.
func (k *Knowledge) IsDocumentReviewPending() bool {
	state, err := k.DocumentReviewState()
	if err != nil {
		return true
	}
	if state == nil {
		return false
	}
	return state.Status != DocumentReviewApproved ||
		(state.ReleaseStatus != DocumentReviewReleasePublishing && state.ReleaseStatus != DocumentReviewReleasePublished)
}

// SetDocumentReviewReleaseState records the index publication handoff state.
func (k *Knowledge) SetDocumentReviewReleaseState(status string, reason string, now time.Time) error {
	state, err := k.DocumentReviewState()
	if err != nil || state == nil {
		return err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	state.ReleaseStatus = status
	if status == DocumentReviewReleaseFailed {
		state.History = append(state.History, KnowledgeReviewEvent{
			Action: "publish_failed", ActorType: "system", Attempt: state.Attempt,
			Reason: reason, OccurredAt: now.UTC(),
		})
	}
	return k.SetDocumentReviewState(state)
}

// InvalidateDocumentReview closes the old decision as superseded when source
// content changes or a reparse starts. The prior vectors must not be exposed
// under a new document version while its new review is pending.
func (k *Knowledge) InvalidateDocumentReview(reason string, now time.Time) error {
	state, err := k.DocumentReviewState()
	if err != nil || state == nil || state.Attempt <= 0 {
		return err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if state.Status != DocumentReviewSuperseded {
		state.History = append(state.History, KnowledgeReviewEvent{
			Action: "superseded", ActorType: "system", Attempt: state.Attempt,
			Reason: reason, OccurredAt: now.UTC(),
		})
	}
	state.Status = DocumentReviewSuperseded
	state.ReleaseStatus = DocumentReviewReleaseBlocked
	state.ReviewedAt = nil
	state.ReviewerID = ""
	state.DecisionReason = reason
	return k.SetDocumentReviewState(state)
}

// AutoReleaseDocumentReview clears any pending review block from a prior
// attempt when the current attempt satisfies the quality gate without human
// intervention. If a prior review record exists, it records an automatic
// release event in history so the audit trail remains continuous.
func (k *Knowledge) AutoReleaseDocumentReview(attempt int, manifestSHA256 string, artifacts []ParseArtifactRef, reason string, now time.Time) error {
	if k == nil {
		return nil
	}
	state, err := k.DocumentReviewState()
	if err != nil || state == nil {
		return err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if state.Attempt > 0 && state.Attempt != attempt {
		state.History = append(state.History, KnowledgeReviewEvent{
			Action: "superseded", ActorType: "system", Attempt: state.Attempt,
			Reason: "a newer parse attempt passed the quality gate", OccurredAt: now.UTC(),
		})
	}
	state.Status = DocumentReviewApproved
	state.ReleaseStatus = DocumentReviewReleasePublished
	state.Attempt = attempt
	state.ManifestSHA256 = manifestSHA256
	state.SourceSHA256 = k.FileHash
	state.ArtifactRefs = append([]ParseArtifactRef(nil), artifacts...)
	state.SubmittedAt = now.UTC()
	reviewedAt := now.UTC()
	state.ReviewedAt = &reviewedAt
	state.ReviewerID = "system:quality_gate"
	state.DecisionReason = reason
	state.History = append(state.History, KnowledgeReviewEvent{
		Action: "auto_approved", ActorType: "system", ActorID: "quality_gate",
		Attempt: attempt, Reason: reason, OccurredAt: reviewedAt,
	})
	return k.SetDocumentReviewState(state)
}
