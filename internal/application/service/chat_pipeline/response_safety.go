package chatpipeline

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/evaluation"
	"github.com/Tencent/WeKnora/internal/guardrails"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/monitoring"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

var pipelineGuardrails = guardrails.New(guardrails.GuardrailsConfig{})
var ErrGuardrailInput = errors.New("the request was blocked by the configured safety policy")

func guardrailMode() string {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("WEKNORA_RAG_GUARDRAILS"))) {
	case "warn":
		return "warn"
	case "block":
		return "block"
	case "anonymize":
		return "anonymize"
	case "review":
		return "review"
	default:
		return ""
	}
}

func enforceOnlineQuality() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("WEKNORA_RAG_ENFORCE_QUALITY")), "true")
}

func NeedsBufferedSafety() bool {
	return guardrailMode() != "" || enforceOnlineQuality()
}

// RestrictsRAGInput reports whether ordinary QA may change or withhold its input.
func RestrictsRAGInput() bool {
	mode := guardrailMode()
	return mode == "block" || mode == "anonymize" || mode == "review"
}

var ErrGuardrailReview = errors.New("the request has been submitted for human review")

// CheckRAGInput inspects text using the same policy as ordinary QA.
func CheckRAGInput(ctx context.Context, query string) error {
	manage := &types.ChatManage{PipelineRequest: types.PipelineRequest{Query: query}}
	return ApplyRAGInputPolicy(ctx, manage)
}

// ApplyRAGInputPolicy inspects the input before retrieval or model calls.
func ApplyRAGInputPolicy(ctx context.Context, manage *types.ChatManage) error {
	mode := guardrailMode()
	if mode == "" {
		return nil
	}
	start := time.Now()
	reason := ""
	injection := pipelineGuardrails.CheckJailbreak(ctx, manage.Query)
	bias := pipelineGuardrails.CheckBias(ctx, manage.Query)
	pii := pipelineGuardrails.CheckPII(ctx, manage.Query)
	switch {
	case !injection.Passed && injection.Severity >= guardrails.SeverityHigh:
		reason = "injection"
	case !bias.Passed:
		reason = "possible_bias"
	case !pii.Passed:
		reason = "sensitive_information"
	}
	status := "ok"
	defer func() { monitoring.RecordRAGStage("input_guardrails", status, time.Since(start)) }()
	if reason != "" {
		status = "flagged"
		if mode == "review" && requestRAGReview(ctx, manage, "input", reason, manage.Query) {
			status = "review"
			return ErrGuardrailReview
		}
		if mode == "review" || mode == "block" || (mode == "anonymize" && reason != "sensitive_information") {
			return ErrGuardrailInput
		}
	}
	if mode == "anonymize" {
		original := manage.Query
		manage.Query = pipelineGuardrails.RedactPII(original)
		if manage.Query != original {
			manage.UserContent = strings.ReplaceAll(manage.UserContent, original, manage.Query)
		}
		manage.RewriteQuery = pipelineGuardrails.RedactPII(manage.RewriteQuery)
	}
	return nil
}

func reviewRAGAnswer(ctx context.Context, models interfaces.ModelService, manage *types.ChatManage, response *types.ChatResponse) {
	start := time.Now()
	mode := guardrailMode()
	status := "ok"
	defer func() { monitoring.RecordRAGStage("output_guardrails", status, time.Since(start)) }()
	if mode != "" {
		visible, restore := protectRAGCitationIDs(manage, response.Content)
		bias := pipelineGuardrails.CheckBias(ctx, visible)
		pii := pipelineGuardrails.CheckPII(ctx, visible)
		reason := ""
		if !bias.Passed {
			reason = "possible_bias"
		} else if !pii.Passed {
			reason = "sensitive_information"
		}
		if reason != "" {
			status = "flagged"
			switch {
			case mode == "review" && requestRAGReview(ctx, manage, "output", reason, response.Content):
				status = "review"
				response.Content = ErrGuardrailReview.Error()
				return
			case mode == "review" || mode == "block" || (mode == "anonymize" && !bias.Passed):
				response.Content = safetyFallback(manage)
				return
			case mode == "anonymize":
				response.Content = restore(pipelineGuardrails.RedactPII(visible))
			}
		}
	}

	if !enforceOnlineQuality() {
		return
	}
	// This gate uses only the context seen by the answer model. Retrieval metrics
	// requiring labelled passages belong to offline evaluations.
	judgeID := strings.TrimSpace(os.Getenv("WEKNORA_EVALUATION_JUDGE_MODEL_ID"))
	if judgeID != "" && judgeID != manage.ChatModelID && strings.TrimSpace(manage.GenerationEvidence) != "" {
		judge, err := models.GetChatModel(ctx, judgeID)
		if err == nil {
			score, err := evaluation.JudgeFaithfulness(ctx, judge, manage.Query, response.Content, manage.GenerationEvidence)
			if err == nil && score != nil && *score >= 0.85 {
				return
			}
		}
	}
	status = "blocked"
	logger.Warnf(ctx, "RAG answer withheld by the evidence quality gate")
	response.Content = safetyFallback(manage)
}

func requestRAGReview(ctx context.Context, manage *types.ChatManage, surface, reason, text string) bool {
	if manage.RequestRAGReview == nil && manage.HoldRAGReview == nil {
		return false
	}
	excerpt := []rune(pipelineGuardrails.RedactPII(text))
	if manage.HoldRAGReview != nil {
		return manage.HoldRAGReview(ctx, surface, reason, string(excerpt[:min(len(excerpt), 500)]), text)
	}
	return manage.RequestRAGReview(ctx, surface, reason, string(excerpt[:min(len(excerpt), 500)]))
}

func safetyFallback(manage *types.ChatManage) string {
	if value := strings.TrimSpace(manage.FallbackResponse); value != "" {
		return value
	}
	if strings.HasPrefix(strings.ToLower(manage.Language), "zh") {
		return "无法根据现有证据提供可核实的回答。"
	}
	return "I could not verify an answer from the available evidence."
}

var ragCitationTag = regexp.MustCompile(`<kb\b[^<>]*?/?>`)
var ragCitationIDAttribute = regexp.MustCompile(`(?:chunk_id|kb_id)="([a-fA-F0-9-]{36})"`)

// Exempt only source-verified machine citation IDs, never visible text, titles,
// arbitrary attributes, or unknown references. Anonymization restores them verbatim.
func protectRAGCitationIDs(manage *types.ChatManage, text string) (string, func(string) string) {
	known := map[string]bool{}
	for _, ref := range GroundedAnswerReferences(manage) {
		if ref == nil {
			continue
		}
		known[ref.ID] = true
		known[ref.KnowledgeBaseID] = true
	}
	prefix := "__WEKNORA_CITATION_ATTR_"
	for strings.Contains(text, prefix) {
		prefix = "_" + prefix
	}
	originals := map[string]string{}
	visible := ragCitationTag.ReplaceAllStringFunc(text, func(tag string) string {
		return ragCitationIDAttribute.ReplaceAllStringFunc(tag, func(attribute string) string {
			match := ragCitationIDAttribute.FindStringSubmatch(attribute)
			if !known[match[1]] {
				return attribute
			}
			token := prefix + strconv.FormatInt(int64(len(originals)), 16) + "__"
			originals[token] = attribute
			return token
		})
	})
	return visible, func(value string) string {
		for token, attribute := range originals {
			value = strings.ReplaceAll(value, token, attribute)
		}
		return value
	}
}
