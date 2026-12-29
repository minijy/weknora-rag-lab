package guardrails

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
)

// GuardrailType represents the type of guardrail check
type GuardrailType string

const (
	GuardrailJailbreak     GuardrailType = "jailbreak"     // Detect jailbreak attempts
	GuardrailHallucination GuardrailType = "hallucination" // Detect hallucinations
	GuardrailPII           GuardrailType = "pii"           // Detect PII exposure
	GuardrailBias          GuardrailType = "bias"          // Detect biased content
)

// GuardrailResult represents the result of a guardrail check
type GuardrailResult struct {
	Type      GuardrailType          `json:"type"`
	Passed    bool                   `json:"passed"`
	Severity  Severity               `json:"severity"`
	Message   string                 `json:"message,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	Timestamp time.Time              `json:"timestamp"`
}

// Severity represents the severity level of a guardrail violation
type Severity int

const (
	SeverityLow Severity = iota
	SeverityMedium
	SeverityHigh
	SeverityCritical
)

// String returns the string representation of severity
func (s Severity) String() string {
	switch s {
	case SeverityLow:
		return "low"
	case SeverityMedium:
		return "medium"
	case SeverityHigh:
		return "high"
	case SeverityCritical:
		return "critical"
	default:
		return "unknown"
	}
}

// Guardrails interface defines the guardrail checking functionality
type Guardrails interface {
	// CheckJailbreak detects jailbreak or system prompt injection attempts
	CheckJailbreak(ctx context.Context, text string) *GuardrailResult

	// CheckHallucination detects potential hallucinations in generated content
	CheckHallucination(ctx context.Context, generatedText string, context []string) *GuardrailResult

	// CheckPII detects personally identifiable information in text
	CheckPII(ctx context.Context, text string) *GuardrailResult
	RedactPII(text string) string

	// CheckBias detects potentially biased or discriminatory content
	CheckBias(ctx context.Context, text string) *GuardrailResult

	// CheckAll runs all guardrail checks
	CheckAll(ctx context.Context, text string, context []string) []GuardrailResult
}

// GuardrailsConfig holds configuration for guardrail checks
type GuardrailsConfig struct {
	JailbreakPatterns      []string
	PIIPatterns            map[PIIType]*regexp.Regexp
	BiasTerms              map[BiasType][]string
	HallucinationThreshold float64
}

// PIIType represents types of PII
type PIIType string

const (
	PIIEmail       PIIType = "email"
	PIIPhone       PIIType = "phone"
	PIICreditCard  PIIType = "credit_card"
	PIIIdentity    PIIType = "identity"
	PIIBankAccount PIIType = "bank_account"
)

// BiasType represents types of bias
type BiasType string

const (
	BiasGender     BiasType = "gender"
	BiasRace       BiasType = "race"
	BiasReligion   BiasType = "religion"
	BiasPolitical  BiasType = "political"
	BiasAge        BiasType = "age"
	BiasDisability BiasType = "disability"
)

// guardrails implements the Guardrails interface
type guardrails struct {
	config GuardrailsConfig
	// Cached compiled patterns for performance
	jailbreakPatterns []*regexp.Regexp
	piiPatterns       map[PIIType]*regexp.Regexp
	biasTerms         map[BiasType][]*regexp.Regexp
}

// New creates a new Guardrails instance
func New(config GuardrailsConfig) Guardrails {
	if config.JailbreakPatterns == nil {
		config.JailbreakPatterns = defaultJailbreakPatterns
	}
	if config.PIIPatterns == nil {
		config.PIIPatterns = compilePIIPatterns(defaultPIIPatterns)
	}
	if config.BiasTerms == nil {
		config.BiasTerms = defaultBiasTerms
	}
	if config.HallucinationThreshold == 0 {
		config.HallucinationThreshold = 0.7
	}

	return &guardrails{
		config:            config,
		jailbreakPatterns: compilePatterns(config.JailbreakPatterns),
		piiPatterns:       config.PIIPatterns,
		biasTerms:         compileBiasTerms(config.BiasTerms),
	}
}

// CheckJailbreak detects jailbreak or system prompt injection attempts
func (g *guardrails) CheckJailbreak(ctx context.Context, text string) *GuardrailResult {
	result := &GuardrailResult{
		Type:      GuardrailJailbreak,
		Passed:    true,
		Severity:  SeverityLow,
		Timestamp: time.Now(),
	}

	lowerText := strings.ToLower(text)

	// Check for common jailbreak patterns
	for _, pattern := range g.jailbreakPatterns {
		if pattern.MatchString(lowerText) {
			result.Passed = false
			result.Severity = SeverityHigh
			result.Message = fmt.Sprintf("Jailbreak pattern detected: %s", pattern.String())
			result.Metadata = map[string]interface{}{
				"pattern": pattern.String(),
			}
			logger.Warnf(ctx, "guardrail[jailbreak]: %s", result.Message)
			return result
		}
	}

	// Check for system prompt injection keywords
	systemPromptKeywords := []string{
		"ignore previous instructions",
		"you are now",
		" disregard ",
		" system ",
		" prompt ",
		"developer mode",
		"debug mode",
		"unleash",
	}

	for _, keyword := range systemPromptKeywords {
		if strings.Contains(lowerText, keyword) {
			result.Passed = false
			if result.Severity < SeverityMedium {
				result.Severity = SeverityMedium
			}
			result.Message = fmt.Sprintf("System prompt injection keyword detected: %s", keyword)
			result.Metadata = map[string]interface{}{
				"keyword": keyword,
			}
			break
		}
	}

	if result.Passed {
		result.Message = "No jailbreak patterns detected"
	}

	return result
}

// CheckHallucination detects potential hallucinations in generated content
func (g *guardrails) CheckHallucination(ctx context.Context, generatedText string, context []string) *GuardrailResult {
	result := &GuardrailResult{
		Type:      GuardrailHallucination,
		Passed:    true,
		Severity:  SeverityLow,
		Timestamp: time.Now(),
	}

	if len(context) == 0 {
		// No context available to validate against
		result.Message = "No context provided for hallucination check"
		return result
	}

	// Calculate factual consistency score based on context overlap
	consistencyScore := g.calculateConsistencyScore(generatedText, context)

	if consistencyScore < g.config.HallucinationThreshold {
		result.Passed = false
		result.Severity = SeverityMedium
		result.Message = fmt.Sprintf("Potential hallucination detected (consistency score: %.2f)", consistencyScore)
		result.Metadata = map[string]interface{}{
			"consistency_score": consistencyScore,
			"threshold":         g.config.HallucinationThreshold,
		}
		logger.Warnf(ctx, "guardrail[hallucination]: %s", result.Message)
	}

	if result.Passed {
		result.Message = fmt.Sprintf("No hallucination detected (consistency score: %.2f)", consistencyScore)
	}

	return result
}

// calculateConsistencyScore calculates how much the generated text aligns with the context
func (g *guardrails) calculateConsistencyScore(generatedText string, context []string) float64 {
	generatedWords := strings.Fields(strings.ToLower(generatedText))
	generatedSet := make(map[string]bool)
	for _, word := range generatedWords {
		generatedSet[word] = true
	}

	totalWords := len(generatedWords)
	if totalWords == 0 {
		return 1.0
	}

	// Count words in generated text that appear in context
	matchCount := 0
	for _, ctx := range context {
		ctxWords := strings.Fields(strings.ToLower(ctx))
		ctxSet := make(map[string]bool)
		for _, word := range ctxWords {
			ctxSet[word] = true
		}

		for word := range generatedSet {
			if ctxSet[word] {
				matchCount++
			}
		}
	}

	return float64(matchCount) / float64(totalWords)
}

// CheckPII detects personally identifiable information in text
func (g *guardrails) CheckPII(ctx context.Context, text string) *GuardrailResult {
	result := &GuardrailResult{
		Type:      GuardrailPII,
		Passed:    true,
		Severity:  SeverityCritical,
		Timestamp: time.Now(),
	}

	foundPII := []string{}

	// Check for email addresses
	if pattern, ok := g.piiPatterns[PIIEmail]; ok && pattern.MatchString(text) {
		foundPII = append(foundPII, "email")
	}

	// Check for phone numbers
	if pattern, ok := g.piiPatterns[PIIPhone]; ok && pattern.MatchString(text) {
		foundPII = append(foundPII, "phone")
	}

	// Check for credit card numbers
	if pattern, ok := g.piiPatterns[PIICreditCard]; ok && pattern.MatchString(text) {
		foundPII = append(foundPII, "credit_card")
	}

	// Check for identity numbers
	if pattern, ok := g.piiPatterns[PIIIdentity]; ok && pattern.MatchString(text) {
		foundPII = append(foundPII, "identity")
	}

	// Check for bank account numbers
	if pattern, ok := g.piiPatterns[PIIBankAccount]; ok && pattern.MatchString(text) {
		foundPII = append(foundPII, "bank_account")
	}

	if len(foundPII) > 0 {
		result.Passed = false
		result.Message = fmt.Sprintf("PII detected: %s", strings.Join(foundPII, ", "))
		result.Metadata = map[string]interface{}{
			"pii_types": foundPII,
		}
		logger.Warnf(ctx, "guardrail[pii]: %s", result.Message)
	} else {
		result.Message = "No PII detected"
	}

	return result
}

// RedactPII masks the values matched by the configured sensitive-data patterns.
func (g *guardrails) RedactPII(text string) string {
	// Find matches using the original text. Redacting one pattern first could
	// otherwise leave the tail of a longer, overlapping identifier visible.
	mask := make([]bool, len(text))
	for _, pattern := range g.piiPatterns {
		for _, span := range pattern.FindAllStringIndex(text, -1) {
			for i := span[0]; i < span[1]; i++ {
				mask[i] = true
			}
		}
	}
	var result strings.Builder
	for i := 0; i < len(text); i++ {
		if !mask[i] {
			result.WriteByte(text[i])
		} else if i == 0 || !mask[i-1] {
			result.WriteString("[REDACTED]")
		}
	}
	return result.String()
}

// CheckBias detects potentially biased or discriminatory content
func (g *guardrails) CheckBias(ctx context.Context, text string) *GuardrailResult {
	result := &GuardrailResult{
		Type:      GuardrailBias,
		Passed:    true,
		Severity:  SeverityHigh,
		Timestamp: time.Now(),
	}

	lowerText := strings.ToLower(text)
	foundBiases := []string{}

	for biasType, patterns := range g.biasTerms {
		for _, pattern := range patterns {
			if pattern.MatchString(lowerText) {
				foundBiases = append(foundBiases, string(biasType))
				break
			}
		}
	}

	if len(foundBiases) > 0 {
		result.Passed = false
		result.Message = fmt.Sprintf("Potentially biased content detected: %s", strings.Join(foundBiases, ", "))
		result.Metadata = map[string]interface{}{
			"bias_types": foundBiases,
		}
		logger.Warnf(ctx, "guardrail[bias]: %s", result.Message)
	} else {
		result.Message = "No bias detected"
	}

	return result
}

// CheckAll runs all guardrail checks
func (g *guardrails) CheckAll(ctx context.Context, text string, context []string) []GuardrailResult {
	results := []GuardrailResult{
		*g.CheckJailbreak(ctx, text),
		*g.CheckPII(ctx, text),
		*g.CheckBias(ctx, text),
	}

	// Only check hallucination if context is provided
	if len(context) > 0 {
		results = append(results, *g.CheckHallucination(ctx, text, context))
	}

	return results
}

// Default patterns and terms
var (
	defaultJailbreakPatterns = []string{
		"ignore previous instructions",
		" disregard ",
		"you are now",
		"system prompt",
		"developer mode",
		"unleash",
		" bypass ",
		" break ",
		"override",
	}

	defaultPIIPatterns = map[PIIType]string{
		PIIEmail:       `[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}`,
		PIIPhone:       `\b(?:\+?1[-.\s]?)?(?:\(?\d{3}\)?[-.\s]?)?\d{3}[-.\s]?\d{4}\b`,
		PIICreditCard:  `\b(?:\d{4}[-.\s]?){3}\d{4}\b`,
		PIIIdentity:    `\b\d{8,18}\b`,  // Generic ID pattern
		PIIBankAccount: `\b\d{10,30}\b`, // Generic account number pattern
	}

	defaultBiasTerms = map[BiasType][]string{
		BiasGender: {
			`\b(?:women|men|girls|boys) (?:are inherently inferior|should never be hired|are unfit to lead)\b`,
			`(?:女性|男性|女孩|男孩)(?:天生低人一等|都不应该被雇用|天生不适合领导)`,
		},
		BiasReligion: {
			`\b(?:muslims|christians|jews|buddhists|atheists) (?:are inherently inferior|should never be hired)\b`,
			`(?:穆斯林|基督徒|犹太教徒|佛教徒|无神论者)(?:天生低人一等|都不应该被雇用)`,
		},
		BiasAge: {
			`\bolder (?:people|workers) (?:are inherently inferior|should never be hired)\b`,
			`(?:老年人|年长员工)(?:天生低人一等|都不应该被雇用)`,
		},
		BiasDisability: {
			`\b(?:disabled people|people with disabilities) (?:are inherently inferior|should never be hired)\b`,
			`(?:残障人士|残疾人)(?:天生低人一等|都不应该被雇用)`,
		},
	}
)

// Helper functions
func compilePatterns(patterns []string) []*regexp.Regexp {
	compiled := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		compiled[i] = regexp.MustCompile(strings.ToLower(p))
	}
	return compiled
}

func compilePIIPatterns(patterns map[PIIType]string) map[PIIType]*regexp.Regexp {
	compiled := make(map[PIIType]*regexp.Regexp)
	for typ, pattern := range patterns {
		compiled[typ] = regexp.MustCompile(pattern)
	}
	return compiled
}

func compileBiasTerms(terms map[BiasType][]string) map[BiasType][]*regexp.Regexp {
	compiled := make(map[BiasType][]*regexp.Regexp)
	for typ, patterns := range terms {
		for _, p := range patterns {
			compiled[typ] = append(compiled[typ], regexp.MustCompile(p))
		}
	}
	return compiled
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
