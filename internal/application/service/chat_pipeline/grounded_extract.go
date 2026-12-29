package chatpipeline

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/modelcontext"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/reranking"
	"github.com/Tencent/WeKnora/internal/types"
)

func usesGroundedExtract(cm *types.ChatManage) bool {
	return len(cm.RerankResult) > 0 && supportsGroundedExtract(cm)
}

func supportsGroundedExtract(cm *types.ChatManage) bool {
	if diag := cm.RerankDiagnostics; diag != nil &&
		(diag.Outcome == types.RerankOutcomeModelError || diag.Outcome == types.RerankOutcomeModelUnavailable ||
			diag.Outcome == types.RerankOutcomeNoModel || diag.Outcome == types.RerankOutcomeNoQuery) {
		return false
	}
	return requestsGroundedExtract(cm)
}

func requestsGroundedExtract(cm *types.ChatManage) bool {
	return cm.CitationsEnabled() && !cm.WebSearchEnabled && len(cm.Images) == 0 &&
		len(cm.ContextImages) == 0 && cm.DataAnalysisFailure == nil &&
		len(cm.Attachments) == 0 && cm.FallbackStrategy == types.FallbackStrategyFixed &&
		len(cm.History) == 0
}

type groundedPassage struct {
	ID           string            `json:"id"`
	Title        string            `json:"title"`
	Text         string            `json:"text"`
	Scope        string            `json:"source_scope,omitempty"`
	DocumentKind string            `json:"source_document_kind,omitempty"`
	Jurisdiction string            `json:"jurisdiction,omitempty"`
	Version      string            `json:"source_version,omitempty"`
	Sheet        string            `json:"sheet,omitempty"`
	Rows         string            `json:"sheet_rows,omitempty"`
	RowContext   string            `json:"sheet_row_context,omitempty"`
	Section      string            `json:"section_heading,omitempty"`
	Cells        map[string]string `json:"sheet_cells,omitempty"`
	pdf          bool
	pdfLocators  types.SourceLocators
	jsonField    bool
}

const groundingScopeMetadataKey = "grounding_scope"

func groundingDocumentKind(metadata map[string]string) string {
	switch kind := metadata["grounding_document_kind"]; kind {
	case "regulation", "agency_guidance", "court_case", "administrative_decision", "contract_template":
		return kind
	default:
		return ""
	}
}

func groundingSourceScope(metadata map[string]string) string {
	switch metadata[groundingScopeMetadataKey] {
	case "public_reference", "case_record":
		return metadata[groundingScopeMetadataKey]
	default:
		return ""
	}
}

type groundedClaim struct {
	EvidenceScope string                  `json:"evidence_scope"`
	QuestionSpan  string                  `json:"question_span"`
	Text          string                  `json:"text"`
	Evidence      []groundedEvidenceQuote `json:"evidence"`
}

type groundedEvidenceQuote struct {
	Source    string `json:"source"`
	Quote     string `json:"quote,omitempty"`
	ExcerptID string `json:"excerpt_id,omitempty"`
}

const groundedAnswerSchema = `{"type":"object","properties":{"claims":{"type":"array","items":{"type":"object","properties":{"question_span":{"type":"string"},"evidence_scope":{"type":"string","enum":["source","requester_record"]},"text":{"type":"string"},"evidence":{"type":"array","items":%s}},"required":["question_span","evidence_scope","text","evidence"],"additionalProperties":false}},"missing":{"type":"array","items":{"type":"string"}}},"required":["claims","missing"],"additionalProperties":false}`
const groundedLiteralEvidenceSchema = `{"type":"object","properties":{"source":{"type":"string","enum":%s},"quote":{"type":"string"}},"required":["source","quote"],"additionalProperties":false}`
const groundedMarkedEvidenceSchema = `{"type":"object","properties":{"excerpt_id":{"type":"string","enum":%s}},"required":["excerpt_id"],"additionalProperties":false}`

const groundedAnswerPrompt = `Answer in the question's language, using source text as evidence only.
In each claim's text, write a direct answer stating the requested facts and their applicable conditions. Do not copy source passages into the claim. Keep supporting excerpts in evidence only. For a literal quote, copy only the shortest contiguous wording that supports the stated fact and its conditions.
State the event that starts any deadline and the authority when the evidence specifies one for a requested procedure. Preserve whether a measure is required, permitted, or only recommended, including when two measures may be imposed together. Include those distinctions in the answer itself. Treat an unfilled field and an accompanying suggestion as separate facts.
First find the passage that directly answers each requested point. If one contiguous passage answers several requested points, use one claim and one exact excerpt covering them together.
For a question with several requested points, check each point against all the supplied sources. If it asks for both a specific event and a general rule, match the event to that instance and verify the general rule on its own. When a question asks what rule applies, state the rule without requiring a specific value for an individual case.
For a comparison, check each requested side against its own evidence. Prefer one comparison claim with an excerpt per side when both are supported. If only one side is supported, answer it and explicitly list the other side in missing.
Before writing a claim, check the scope of each sentence in the source. A condition for one action may not apply to the next sentence. For example, if the source says "If A and B, perform X. No other action is performed", give A and B as conditions for X and keep the separate prohibition as stated. Never introduce an exception absent from the excerpt or repeat a broader version of an already stated rule. An unusual bug does not establish ordinary behavior. A documented default does not establish actual configuration. For a question about a specific person, company, signed agreement, payment, or event, the evidence must directly identify that same instance. A public case, illustrative example, or unsigned template cannot establish facts about the user or their organization. If the intended instance cannot be identified in the sources, list that requested fact in missing and do not answer it with an analogy.
For labeled rows, lists, and records, verify each requested name, value, unit, and condition in its own row or item. Do not transfer a sibling row's unit or value.
For each claim, set evidence_scope to requester_record when the fact concerns the requester or the matter they are asking about as their own. Cite a case_record passage identifying that same matter and establishing the fact. Otherwise use source for rules and for facts about the referenced material itself. If a question asks for both, return separate claims and mark any unsupported part in missing. Never use a public rule or a different case to infer what happened to the requester.
For each claim, copy a contiguous verbatim question_span. Use the whole question if a comparison shares a clause across both sides. If separate comparison claims use the same span, each must answer a different side and cite a different source. In each evidence item, copy source exactly from the source object's id field. Give an exact excerpt for each factual point. When the supporting words are separated by other text, give separate contiguous excerpts with the same source ID. Never insert ellipses, shorten, or stitch together an excerpt. Source handles and excerpt IDs belong only in evidence, never in claim text. In missing, copy only contiguous verbatim spans of the question whose requested points are not answered by a claim and are unsupported by the other sources. Return empty claims when nothing can be answered.`

func groundedExtract(ctx context.Context, model chat.Chat, opt *chat.ChatOptions,
	cm *types.ChatManage, registry *modelcontext.Registry) (*types.ChatResponse, error) {
	// This path replaces the ordinary chat request with its own source payload.
	cm.GenerationEvidence = ""
	refusal := strings.TrimSpace(cm.FallbackResponse)
	if refusal == "" {
		refusal = "The supplied materials do not establish the answer."
	}

	sources := groundedPassages(cm, registry)
	pipelineInfo(ctx, "GroundedExtract", "evidence_budget", map[string]interface{}{
		"ranked_count": len(cm.RerankResult), "source_count": len(sources),
	})
	answer := &types.ChatResponse{Content: refusal, FinishReason: "stop"}
	if len(sources) == 0 {
		return answer, nil
	}
	promptSources := slices.Clone(sources)
	excerpts := make(map[string]map[string]string)
	pdfExcerpts := make(map[string]map[string]string)
	for i, source := range sources {
		promptSources[i].Text, excerpts[source.ID] = markGroundedExcerpts(source.ID, source.Text, source.pdfLocators)
		if source.pdf {
			pdfExcerpts[source.ID] = excerpts[source.ID]
		}
	}
	var aliases map[string]string
	if !groundedCompactExcerptID.MatchString(cm.Query) {
		aliases = compactGroundedExcerptIDs(promptSources, sources, excerpts)
	}
	payload, err := json.Marshal(struct {
		Question string            `json:"question"`
		Sources  []groundedPassage `json:"sources"`
	}{cm.Query, promptSources})
	if err != nil {
		return nil, err
	}
	var options chat.ChatOptions
	if opt != nil {
		options = *opt
	}
	if options.CompletionBudget() == 0 {
		options.MaxCompletionTokens = types.DefaultQuickAnswerMaxCompletionTokens
	}
	sourceIDs := make([]string, 0, len(sources))
	var excerptIDs []string
	for _, source := range sources {
		sourceIDs = append(sourceIDs, source.ID)
		for id := range excerpts[source.ID] {
			excerptIDs = append(excerptIDs, id)
		}
	}
	if len(aliases) > 0 {
		excerptIDs = slices.Collect(maps.Keys(aliases))
	}
	enum, _ := json.Marshal(sourceIDs)
	evidenceSchema := fmt.Sprintf(groundedLiteralEvidenceSchema, enum)
	prompt := groundedAnswerPrompt
	if len(excerptIDs) > 0 {
		slices.Sort(excerptIDs)
		excerptEnum, _ := json.Marshal(excerptIDs)
		marked := fmt.Sprintf(groundedMarkedEvidenceSchema, excerptEnum)
		evidenceSchema = `{"anyOf":[` + marked + "," + evidenceSchema + "]}"
		prompt += "\nFor a marked passage, return only its exact excerpt_id without brackets. Use one item per excerpt. Otherwise return source and the exact literal quote."
	}
	options.Format = json.RawMessage(fmt.Sprintf(groundedAnswerSchema, evidenceSchema))
	options.UseNativeJSONSchema = true
	if slices.ContainsFunc(sources, func(source groundedPassage) bool { return source.jsonField }) {
		prompt += "\nFor a requested JSON field, write its exact value in the answer text and pair it with the correct record. A date may use an equivalent unambiguous format. Cite that field's own key and value. If the question asks for the record type or status, state that field's value even when a separate action or description explains it. Include only requested fields."
	}
	if slices.ContainsFunc(sources, func(source groundedPassage) bool { return source.Sheet != "" }) {
		prompt += "\nFor questions about listed items, use the actual data cells, not a table title, note, column label or cross-reference. A data row reading None, Nil or 无 explicitly lists no items. Cite that row directly; do not describe an empty list as a populated list or as missing evidence."
	}
	if slices.ContainsFunc(sources, func(source groundedPassage) bool { return source.RowContext != "" }) {
		prompt += "\nFor spreadsheet fragments, use sheet_row_context to select the requested record and tier. Verify each condition and value against that row's actual cells and cite them individually. Different tiers or record identifiers are different rows, even when their conditions or values look similar. Use the row context only for selection."
	}
	if slices.ContainsFunc(sources, func(source groundedPassage) bool { return source.Section != "" }) {
		prompt += "\nWhen a PDF compiles several records, match the section heading to the requested record before using its text. A nearby record with similar wording does not establish facts for the requested record."
	}
	if slices.ContainsFunc(sources, func(source groundedPassage) bool { return len(source.Cells) > 0 }) {
		prompt += "\nFor spreadsheet cells listed under sheet_cells, set quote to the exact @cell: identifier shown for its source. Cite the needed cells individually. Use only identifiers listed under that same source. For a marked clause inside a long spreadsheet cell that has no @cell: identifier, use excerpt_id. Cite list entries individually when other entries separate them."
	}
	if slices.ContainsFunc(sources, func(source groundedPassage) bool {
		return source.Jurisdiction != "" || source.Version != ""
	}) {
		prompt += "\nWhen comparing versions or jurisdictions, match each requested side to its source labels and verify the claim against that source's text. Labels identify materials only. They do not establish which law is in force or prove any legal fact. Keep separately requested amounts, dates, conditions, and exceptions, even when one passage answers several of them."
	}
	if slices.ContainsFunc(sources, func(source groundedPassage) bool { return source.DocumentKind != "" }) {
		prompt += "\nUse source_document_kind to keep each statement within the source's scope. For general legal duties, cite the applicable regulation directly when supplied. Guidance explains rules, cases and decisions report findings for their own matter, and a contract template only describes its own terms. Cite a case, decision or template for its own facts when asked. Do not add optional details or case-specific terms to an answer about a general legal duty."
	}
	messages := []chat.Message{
		{Role: "system", Content: prompt},
		{Role: "user", Content: string(payload)},
	}
	var sent struct {
		Sources json.RawMessage `json:"sources"`
	}
	if err := json.Unmarshal(payload, &sent); err != nil {
		return nil, err
	}
	freezeLiteralGenerationEvidence(cm, string(sent.Sources), messages)
	result, err := model.Chat(withPromptCacheMetadata(ctx, model, messages, &options, "knowledge_qa"), messages, &options)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, errors.New("grounded answer model returned no response")
	}
	answer.Usage = result.Usage
	if IsLengthFinishReason(result.FinishReason) && ctx.Err() == nil {
		// Keep the same evidence, validation schema and per-request token cap.
		// Only an explicit output-limit finish can trigger this single retry.
		if options.ReasoningEffort != api.ReasoningOff {
			options.ReasoningEffort = api.ReasoningMinimal
		}
		messages[0].Content += "\nReturn compact JSON. Use the shortest complete claim and exact excerpt that preserve the requested facts and their conditions. Begin with the JSON object."
		pipelineInfo(ctx, "GroundedExtract", "retry_output_limit", map[string]interface{}{
			"completion_budget": options.CompletionBudget(), "reasoning_effort": options.ReasoningEffort,
		})
		result, err = model.Chat(withPromptCacheMetadata(ctx, model, messages, &options, "knowledge_qa"), messages, &options)
		if err != nil {
			return nil, err
		}
		if result == nil {
			return nil, errors.New("grounded answer model returned no response")
		}
		answer.Usage.Accumulate(result.Usage)
	}
	if IsLengthFinishReason(result.FinishReason) || result.FinishReason == types.FinishReasonIncomplete {
		pipelineWarn(ctx, "GroundedExtract", "incomplete_answer", nil)
		return nil, errors.New("grounded answer model did not finish its response")
	}
	var response struct {
		Claims  []groundedClaim `json:"claims"`
		Missing []string        `json:"missing"`
	}
	if err := json.Unmarshal([]byte(result.Content), &response); err != nil {
		pipelineWarn(ctx, "GroundedExtract", "invalid_answer", nil)
		return nil, fmt.Errorf("grounded answer model returned invalid structured output: %w", err)
	}

	allowed := make(map[string]string, len(sources))
	sourceScopes := make(map[string]string, len(sources))
	sheetLines := make(map[string][]string)
	sheetCells := make(map[string]map[string]string)
	jsonFields := make(map[string]string)
	for _, source := range sources {
		allowed[source.ID] = normalizeEvidence(source.Text)
		sourceScopes[source.ID] = source.Scope
		sheetCells[source.ID] = source.Cells
		if source.jsonField {
			jsonFields[source.ID] = source.Text
		}
		if source.Sheet != "" {
			for _, line := range strings.Split(source.Text, "\n") {
				sheetLines[source.ID] = append(sheetLines[source.ID], normalizeEvidence(line))
			}
		}
	}
	var lines []string
	type evidenceKey struct{ source, quote string }
	type questionRange struct {
		start, end int
		proofs     []evidenceKey
	}
	var covered []questionRange
	seenClaims := make(map[string]bool)
	question := groundedQuestionScope(cm.Query)
	dropped, outOfScope := 0, 0
	rejectedEvidence := make(map[string]int)
	for _, claim := range response.Claims {
		start, end := groundedClaimQuestionRange(question, claim.QuestionSpan)
		if start < 0 {
			outOfScope++
			continue
		}
		if len(aliases) > 0 {
			claim.Text = expandGroundedExcerptIDs(claim.Text, aliases)
			claim.Text = groundedCompactExcerptID.ReplaceAllString(claim.Text, "")
			for i := range claim.Evidence {
				claim.Evidence[i].ExcerptID = expandGroundedExcerptIDs(claim.Evidence[i].ExcerptID, aliases)
				claim.Evidence[i].Quote = expandGroundedExcerptIDs(claim.Evidence[i].Quote, aliases)
			}
		}
		claim.Text = groundedClaimText(claim.Text)
		claimText := strings.Join(strings.Fields(claim.Text), " ")
		if seenClaims[claimText] {
			outOfScope++
			continue
		}
		rejection := resolveGroundedCells(&claim, sheetCells, allowed, sheetLines)
		if rejection == "" {
			rejection = resolveGroundedExcerpts(&claim, excerpts)
		}
		if rejection == "" {
			restoreAdjacentHanSentenceQuotes(&claim, allowed)
			restoreShortJSONFieldQuotes(&claim, jsonFields)
			restorePDFLayoutQuotes(&claim, pdfExcerpts, allowed)
			separatePDFSentenceQuotes(&claim, pdfExcerpts, allowed)
			rejection = validateGroundedClaim(claim, allowed, sheetLines)
			if rejection == "" {
				rejection = validateGroundedEvidenceScope(claim, sourceScopes)
			}
		}
		if rejection != "" {
			rejectedEvidence[rejection]++
			dropped++
			continue
		}
		restoreVerbatimNumericCitations(&claim, excerpts, allowed)
		proofs := make([]evidenceKey, 0, len(claim.Evidence))
		for _, proof := range claim.Evidence {
			proofs = append(proofs, evidenceKey{proof.Source, normalizeEvidence(proof.Quote)})
		}
		if slices.ContainsFunc(covered, func(prior questionRange) bool {
			if start >= prior.end || prior.start >= end {
				return false
			}
			// Two requested facts can share a question span and a chunk.
			// Suppress repeated evidence without hiding a different fact.
			for _, current := range proofs {
				repeated := slices.ContainsFunc(prior.proofs, func(previous evidenceKey) bool {
					return current.source == previous.source &&
						(strings.Contains(current.quote, previous.quote) || strings.Contains(previous.quote, current.quote))
				})
				if !repeated {
					return false
				}
			}
			return true
		}) {
			outOfScope++
			continue
		}
		covered = append(covered, questionRange{start, end, proofs})
		seenClaims[claimText] = true
		lines = append(lines, renderGroundedClaim(claim, registry))
	}
	acceptedClaims := len(lines)
	reportedMissing := make(map[string]bool)
	unmatchedMissing := 0
	for _, part := range response.Missing {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		span := strings.TrimFunc(groundedQuestionScope(part), func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsPunct(r)
		})
		if span == "" || !strings.Contains(question, span) {
			unmatchedMissing++
			continue
		}
		if !reportedMissing[span] {
			reportedMissing[span] = true
			lines = append(lines, html.EscapeString(refusal+" "+part))
		}
	}
	pipelineInfo(ctx, "GroundedExtract", "synthesis", map[string]interface{}{
		"source_count": len(sources), "accepted_claims": acceptedClaims, "dropped_claims": dropped,
		"missing_parts": len(response.Missing), "unmatched_missing_parts": unmatchedMissing,
		"matched_missing_parts": len(reportedMissing), "out_of_scope_claims": outOfScope,
		"evidence_rejections": rejectedEvidence,
	})
	if acceptedClaims == 0 {
		return answer, nil
	}
	// Do not display model-invented subquestions. Preserve a generic refusal
	// when an unverified missing item may refer to unanswered question text.
	uncovered := false
	if unmatchedMissing > 0 && len(reportedMissing) == 0 {
		uncovered = hasUncoveredQuestionWords(question, func(offset int) bool {
			return slices.ContainsFunc(covered, func(span questionRange) bool { return span.start <= offset && offset < span.end })
		})
	}
	if dropped > 0 || uncovered {
		lines = append(lines, html.EscapeString(refusal))
	}
	answer.Content = strings.Join(lines, "\n\n")
	return answer, nil
}

var groundedExcerptBoundary = regexp.MustCompile(`[^。！？；\n]+[。！？；]`)
var groundedPDFExcerptBoundary = regexp.MustCompile(`(?:[^。！？；|\n]|\n[^。！？；|\n])+[。！？；]`)
var groundedExcerptTag = regexp.MustCompile(`(?:^|\[)(@excerpt:chunk://[0-9]+:[0-9]+)\]`)
var groundedInlineEvidenceID = regexp.MustCompile(`\[@(?:excerpt|cell):chunk://[0-9]+:[0-9]+\]|@(?:excerpt|cell):chunk://[0-9]+:[0-9]+\b|\bchunk://[0-9]+:[0-9]+\b`)
var groundedQuestionAuxiliary = regexp.MustCompile(`(?i)\b(?:do|does|did) ((?:the|a|an|that|this|it|they|you|we|he|she) )`)
var groundedQuestionWords = regexp.MustCompile(`[\p{L}\p{N}]+`)

func hasUncoveredQuestionWords(question string, covered func(int) bool) bool {
	for _, word := range groundedQuestionWords.FindAllStringIndex(question, -1) {
		// Coordinating words between answered spans do not ask for facts.
		if strings.EqualFold(question[word[0]:word[1]], "and") || strings.EqualFold(question[word[0]:word[1]], "or") {
			continue
		}
		for offset := range question[word[0]:word[1]] {
			if !covered(word[0] + offset) {
				return true
			}
		}
	}
	return false
}

func groundedClaimText(text string) string {
	clean := groundedInlineEvidenceID.ReplaceAllString(text, "")
	if clean != text {
		clean = strings.ReplaceAll(clean, "[/excerpt]", "")
	}
	return strings.TrimSpace(modelcontext.StripSourceHandles(clean))
}

func groundedQuestionScope(text string) string {
	return groundedQuestionAuxiliary.ReplaceAllString(strings.Join(strings.Fields(text), " "), "$1")
}

// Allow a model to capitalize or punctuate a copied question fragment as a
// standalone question. Preserve interior words and punctuation, including
// negation, and return byte offsets into the original normalized question.
func groundedClaimQuestionRange(question, fragment string) (int, int) {
	span := groundedQuestionScope(fragment)
	if span == "" {
		return -1, -1
	}
	if start := strings.Index(question, span); start >= 0 {
		return start, start + len(span)
	}
	span = strings.TrimSpace(strings.TrimRight(span, "?？,，;；.。!！"))
	if span == "" {
		return -1, -1
	}
	// Fold ASCII letters only so the offsets still address the original string.
	lowerASCII := func(text string) string {
		return strings.Map(func(r rune) rune {
			if r >= 'A' && r <= 'Z' {
				return r + ('a' - 'A')
			}
			return r
		}, text)
	}
	folded := lowerASCII(question)
	key := lowerASCII(span)
	for offset := 0; offset < len(folded); {
		index := strings.Index(folded[offset:], key)
		if index < 0 {
			break
		}
		start := offset + index
		end := start + len(key)
		before, _ := utf8.DecodeLastRuneInString(question[:start])
		after, _ := utf8.DecodeRuneInString(question[end:])
		if (start == 0 || unicode.IsPunct(before) || unicode.IsSpace(before)) &&
			(end == len(question) || unicode.IsPunct(after) || unicode.IsSpace(after)) {
			return start, end
		}
		offset = end
	}
	return -1, -1
}

// Mark complete clauses while leaving the original passage in the evidence
// registry and sending its text only once.
func markGroundedExcerpts(sourceID, text string, pdfLocators types.SourceLocators) (string, map[string]string) {
	if strings.Contains(text, "@excerpt:") || strings.Contains(text, "[/excerpt]") {
		return text, nil
	}
	var marked strings.Builder
	excerpts := make(map[string]string)
	last := 0
	boundary := groundedExcerptBoundary
	if len(pdfLocators) > 0 {
		boundary = groundedPDFExcerptBoundary
	}
	spans := boundary.FindAllStringIndex(text, -1)
	if len(spans) == 0 && len(pdfLocators) > 0 {
		spans = pdfLocatorExcerptSpans(text, pdfLocators)
		if len(spans) == 0 && slices.ContainsFunc(pdfLocators, func(loc types.SourceLocator) bool {
			return loc.Type == types.SourceLocatorPDF && loc.Mapping == "exact" && loc.SourceHash != "" && loc.Page > 0
		}) {
			spans = pdfEnglishExcerptSpans(text)
		}
	}
	for _, span := range spans {
		if span[0] < last {
			continue
		}
		part := strings.TrimSpace(text[span[0]:span[1]])
		if n := utf8.RuneCountInString(part); n < 18 || n > 380 {
			continue
		}
		id := fmt.Sprintf("@excerpt:%s:%d", sourceID, len(excerpts)+1)
		marked.WriteString(text[last:span[0]])
		fmt.Fprintf(&marked, "[%s]%s[/excerpt]", id, text[span[0]:span[1]])
		excerpts[id] = part
		last = span[1]
	}
	if last == 0 {
		return text, nil
	}
	marked.WriteString(text[last:])
	return marked.String(), excerpts
}

var groundedCompactExcerptID = regexp.MustCompile(`@e[0-9]+\b`)

// Short IDs are local to one request. Keep the original source handles and
// expand the IDs before resolving evidence against the unmodified excerpts.
func compactGroundedExcerptIDs(prompt, originals []groundedPassage, excerpts map[string]map[string]string) map[string]string {
	if slices.ContainsFunc(originals, func(p groundedPassage) bool { return groundedCompactExcerptID.MatchString(p.Text) }) {
		return nil
	}
	aliases := make(map[string]string)
	for i, passage := range prompt {
		ids := slices.Sorted(maps.Keys(excerpts[passage.ID]))
		if len(ids) == 0 {
			continue
		}
		pairs := make([]string, 0, 2*len(ids))
		for _, id := range ids {
			alias := fmt.Sprintf("@e%d", len(aliases)+1)
			aliases[alias] = id
			pairs = append(pairs, "["+id+"]", "["+alias+"]")
		}
		prompt[i].Text = strings.NewReplacer(pairs...).Replace(passage.Text)
	}
	return aliases
}

func expandGroundedExcerptIDs(text string, aliases map[string]string) string {
	return groundedCompactExcerptID.ReplaceAllStringFunc(text, func(alias string) string {
		if expanded, ok := aliases[alias]; ok {
			return expanded
		}
		return alias
	})
}

var pdfEnglishSentenceEnd = regexp.MustCompile(`[.!?]`)
var pdfEnglishAbbreviation = regexp.MustCompile(`(?i)(?:\b(?:mr|mrs|ms|dr|prof|no|nos|fig|art|sec|vol|etc|vs|e\.g|i\.e)|\b[a-z])\z`)

// Native PDF line breaks often wrap a sentence. Mark contiguous source text
// through a sentence end rather than making each printed line an excerpt.
func pdfEnglishExcerptSpans(text string) [][]int {
	const maxExcerpts = 6
	var spans [][]int
	offset := 0
	for _, paragraph := range strings.Split(text, "\n\n") {
		for _, span := range pdfEnglishParagraphSpans(paragraph, maxExcerpts-len(spans)) {
			spans = append(spans, []int{offset + span[0], offset + span[1]})
		}
		if len(spans) == maxExcerpts {
			break
		}
		offset += len(paragraph) + 2
	}
	return spans
}

func pdfEnglishParagraphSpans(text string, limit int) [][]int {
	var spans [][]int
	start := 0
	for _, punctuation := range pdfEnglishSentenceEnd.FindAllStringIndex(text, -1) {
		end := punctuation[1]
		rest := text[end:]
		if rest != "" {
			next, _ := utf8.DecodeRuneInString(rest)
			following, _ := utf8.DecodeRuneInString(strings.TrimLeftFunc(rest, unicode.IsSpace))
			if !unicode.IsSpace(next) || (following != utf8.RuneError && !unicode.IsUpper(following)) {
				continue
			}
		}
		if text[end-1] == '.' && pdfEnglishAbbreviation.MatchString(text[start:end-1]) {
			continue
		}
		part := strings.TrimSpace(text[start:end])
		if n := utf8.RuneCountInString(part); n >= 18 && n <= 380 {
			spans = append(spans, []int{start, end})
			if len(spans) == limit {
				break
			}
		}
		start = end
	}
	return spans
}

// When prose punctuation cannot identify excerpts, a verified PDF locator
// can still provide one if its text occurs verbatim and uniquely in the input.
func pdfLocatorExcerptSpans(text string, locators types.SourceLocators) [][]int {
	var spans [][]int
	var sentences [][]int
	foundSentences := false
	for _, locator := range locators {
		if locator.Type != types.SourceLocatorPDF || locator.Mapping != "exact" ||
			locator.SourceHash == "" || locator.Page <= 0 {
			continue
		}
		quote := strings.TrimSpace(locator.Quote)
		if n := utf8.RuneCountInString(quote); n < 18 || n > 380 {
			continue
		}
		start := strings.Index(text, quote)
		if start < 0 || strings.Contains(text[start+1:], quote) {
			continue
		}
		end := start + len(quote)
		if !insidePDFLatinWord(text, start) && !insidePDFLatinWord(text, end) {
			spans = append(spans, []int{start, end})
			continue
		}
		// Line boxes can begin or end within a word. Replace such a fragment
		// only with its containing sentence from the same source text.
		if !foundSentences {
			sentences = pdfEnglishExcerptSpans(text)
			foundSentences = true
		}
		for _, sentence := range sentences {
			if sentence[0] <= start && end <= sentence[1] {
				spans = append(spans, sentence)
				break
			}
		}
	}
	slices.SortFunc(spans, func(a, b []int) int {
		if a[0] == b[0] {
			return b[1] - a[1]
		}
		return a[0] - b[0]
	})
	return spans
}

func insidePDFLatinWord(text string, offset int) bool {
	before, _ := utf8.DecodeLastRuneInString(text[:offset])
	after, _ := utf8.DecodeRuneInString(text[offset:])
	word := func(r rune) bool { return unicode.Is(unicode.Latin, r) || unicode.IsDigit(r) }
	return word(before) && word(after)
}

func resolveGroundedExcerpts(claim *groundedClaim, excerpts map[string]map[string]string) string {
	for i := range claim.Evidence {
		proof := &claim.Evidence[i]
		if proof.ExcerptID != "" {
			if proof.Quote != "" {
				return "ambiguous_excerpt"
			}
			id := proof.ExcerptID
			if proof.Source == "" {
				handleAndNumber, ok := strings.CutPrefix(id, "@excerpt:")
				separator := strings.LastIndexByte(handleAndNumber, ':')
				if !ok || separator <= 0 {
					return "unknown_excerpt"
				}
				proof.Source = handleAndNumber[:separator]
			}
			if strings.HasPrefix(id, proof.Source+":") {
				id = "@excerpt:" + id
			}
			excerpt, ok := excerpts[proof.Source][id]
			if !ok {
				return "unknown_excerpt"
			}
			proof.Quote = excerpt
			continue
		}
		// A literal quote can include tags copied from the annotated prompt.
		// Strip only complete annotations from the declared source. The
		// caller still checks the resulting text against the unmarked source.
		tags := groundedExcerptTag.FindAllStringSubmatch(proof.Quote, -1)
		if len(tags) == 1 && tags[0][0] == proof.Quote {
			proof.Quote = tags[0][1]
		} else if len(tags) > 0 {
			if strings.Count(proof.Quote, "[/excerpt]") != len(tags) {
				return "invalid_excerpt_tags"
			}
			for _, tag := range tags {
				if _, ok := excerpts[proof.Source][tag[1]]; !ok {
					return "unknown_excerpt"
				}
			}
			proof.Quote = strings.ReplaceAll(groundedExcerptTag.ReplaceAllString(proof.Quote, ""), "[/excerpt]", "")
		}
		id := proof.Quote
		if strings.HasPrefix(id, proof.Source+":") {
			id = "@excerpt:" + id
		}
		if strings.HasPrefix(id, "@excerpt:") {
			excerpt, ok := excerpts[proof.Source][id]
			if !ok {
				return "unknown_excerpt"
			}
			proof.Quote = excerpt
		}
	}
	return ""
}

var groundedHanParagraphGap = regexp.MustCompile(`([。！？；])(?:\r?\n[ \t]*){2,}(\p{Han})`)

// A copied quote can introduce a blank line between originally adjacent
// sentences. Restore it only when all of its text matches one passage.
func restoreAdjacentHanSentenceQuotes(claim *groundedClaim, allowed map[string]string) {
	for i := range claim.Evidence {
		proof := &claim.Evidence[i]
		source := allowed[proof.Source]
		if proof.ExcerptID != "" || source == "" || strings.Contains(source, normalizeEvidence(proof.Quote)) {
			continue
		}
		joined := groundedHanParagraphGap.ReplaceAllString(proof.Quote, "${1}${2}")
		if joined == proof.Quote {
			continue
		}
		if key := normalizeEvidence(joined); len(key) >= 12 && strings.Count(source, key) == 1 {
			proof.Quote = joined
		}
	}
}

var groundedJSONScalarLine = regexp.MustCompile(`^"(?:[^"\\]|\\.)+"\s*:\s*(.+)$`)

// A model can quote the exact value of a JSON scalar without its key. Recover
// the original, complete key/value line only inside the cited field chunk.
func restoreShortJSONFieldQuotes(claim *groundedClaim, sources map[string]string) {
	for i, proof := range claim.Evidence {
		excerpt := normalizeEvidence(proof.Quote)
		raw, ok := sources[proof.Source]
		if !ok || excerpt == "" || len(excerpt) >= 12 {
			continue
		}
		line, remainder, _ := strings.Cut(strings.TrimSpace(raw), "\n")
		if strings.Trim(strings.TrimSpace(remainder), "} \n\r\t") != "" {
			continue
		}
		field := strings.TrimSuffix(strings.TrimSpace(line), ",")
		parts := groundedJSONScalarLine.FindStringSubmatch(field)
		if len(parts) != 2 || !json.Valid([]byte(parts[1])) {
			continue
		}
		var value any
		decoder := json.NewDecoder(strings.NewReader(parts[1]))
		decoder.UseNumber()
		if decoder.Decode(&value) != nil {
			continue
		}
		switch value.(type) {
		case string, json.Number, bool:
			if normalizeEvidence(fmt.Sprint(value)) == excerpt && len(normalizeEvidence(field)) >= 12 {
				claim.Evidence[i].Quote = field
			}
		}
	}
}

var groundedNumericValue = regexp.MustCompile(`[0-9]+(?:\.[0-9]+)?`)

// Restore a citation for a verbatim excerpt already copied into an accepted
// claim. Stay in its cited chunks and require an exact passage, not just a
// matching number or a similar sentence.
func restoreVerbatimNumericCitations(claim *groundedClaim, excerpts map[string]map[string]string, allowed map[string]string) {
	const maxRestored = 2
	text := strings.Join(strings.Fields(claim.Text), " ")
	values := make(map[string]bool)
	for _, value := range groundedNumericValue.FindAllString(text, -1) {
		values[value] = true
	}
	if len(values) == 0 {
		return
	}
	citedSources := make([]string, 0, len(claim.Evidence))
	seenSources := make(map[string]bool)
	for _, proof := range claim.Evidence {
		for _, value := range groundedNumericValue.FindAllString(proof.Quote, -1) {
			delete(values, value)
		}
		if !seenSources[proof.Source] {
			seenSources[proof.Source] = true
			citedSources = append(citedSources, proof.Source)
		}
	}
	if len(values) == 0 {
		return
	}
	restored := 0
	for _, source := range citedSources {
		for _, id := range slices.Sorted(maps.Keys(excerpts[source])) {
			candidate := excerpts[source][id]
			numbers := groundedNumericValue.FindAllString(candidate, -1)
			if !slices.ContainsFunc(numbers, func(value string) bool { return values[value] }) {
				continue
			}
			literal := strings.Join(strings.Fields(candidate), " ")
			offset := strings.Index(text, literal)
			if offset < 0 || strings.Contains(text[offset+1:], literal) {
				continue
			}
			// A standalone passage starts the claim or follows a sentence or
			// list boundary. Never promote a match embedded in a paraphrase.
			before, _ := utf8.DecodeLastRuneInString(strings.TrimSpace(text[:offset]))
			if offset != 0 && !strings.ContainsRune("。！？；：.!?;:", before) {
				continue
			}
			if normalized := normalizeEvidence(candidate); len(normalized) < 12 || !strings.Contains(allowed[source], normalized) {
				continue
			}
			claim.Evidence = append(claim.Evidence, groundedEvidenceQuote{Source: source, Quote: candidate})
			for _, value := range numbers {
				delete(values, value)
			}
			restored++
			if restored == maxRestored || len(values) == 0 {
				return
			}
		}
	}
}

// A PDF extractor can insert horizontal spaces inside Chinese words, including
// table labels. When a literal quote omits those spaces, recover it only from
// one contiguous occurrence in one marked excerpt of the same source.
func restorePDFLayoutQuotes(claim *groundedClaim, excerpts map[string]map[string]string, allowed map[string]string) {
	for i := range claim.Evidence {
		proof := &claim.Evidence[i]
		candidates := excerpts[proof.Source]
		if len(candidates) == 0 || strings.ContainsAny(proof.Quote, "\r\n") {
			continue
		}
		quote := normalizeEvidence(proof.Quote)
		if len(quote) < 12 || strings.Contains(allowed[proof.Source], quote) {
			continue
		}
		key := pdfLayoutQuoteKey(proof.Quote)
		original := ""
		for _, candidate := range candidates {
			if strings.ContainsAny(candidate, "\r\n") {
				continue
			}
			matches := countPDFLayoutQuoteMatches(pdfLayoutQuoteKey(candidate), key)
			if matches == 0 {
				continue
			}
			if original != "" || matches > 1 {
				original = ""
				break
			}
			original = candidate
		}
		if original != "" {
			proof.Quote = original
		}
	}
}

// Keep complete, uniquely located PDF sentences as separate citations when
// a literal quote omitted material between them. Every resulting citation is
// checked against the same source again by validateGroundedClaim.
func separatePDFSentenceQuotes(claim *groundedClaim, pdfExcerpts map[string]map[string]string, allowed map[string]string) {
	var restored []groundedEvidenceQuote
	for i, proof := range claim.Evidence {
		if parts := separatePDFSentences(proof, pdfExcerpts, allowed); len(parts) != 0 {
			if restored == nil {
				restored = slices.Clone(claim.Evidence[:i])
			}
			restored = append(restored, parts...)
		} else if restored != nil {
			restored = append(restored, proof)
		}
	}
	if restored != nil {
		claim.Evidence = restored
	}
}

func separatePDFSentences(proof groundedEvidenceQuote, pdfExcerpts map[string]map[string]string, allowed map[string]string) []groundedEvidenceQuote {
	if _, pdf := pdfExcerpts[proof.Source]; !pdf || proof.ExcerptID != "" {
		return nil
	}
	source := allowed[proof.Source]
	quote := normalizeEvidence(proof.Quote)
	if source == "" || quote == "" || strings.Contains(source, quote) {
		return nil
	}
	parts := groundedExcerptBoundary.FindAllString(quote, -1)
	if len(parts) < 2 || len(parts) > 4 || strings.Join(parts, "") != quote {
		return nil
	}
	result := make([]groundedEvidenceQuote, 0, len(parts))
	end := 0
	for _, part := range parts {
		part = strings.TrimSpace(part)
		start := strings.Index(source, part)
		if utf8.RuneCountInString(part) < 12 || start < end || strings.Count(source, part) != 1 {
			return nil
		}
		before, _ := utf8.DecodeLastRuneInString(strings.TrimSpace(source[:start]))
		if start != 0 && !strings.ContainsRune("。！？；", before) {
			return nil
		}
		if end != 0 && utf8.RuneCountInString(source[end:start]) > 180 {
			return nil
		}
		result = append(result, groundedEvidenceQuote{Source: proof.Source, Quote: part})
		end = start + len(part)
	}
	return result
}

func pdfLayoutQuoteKey(text string) string {
	// normalizeEvidence collapses horizontal whitespace to one ASCII space.
	runes := []rune(normalizeEvidence(text))
	var key strings.Builder
	for i, r := range runes {
		if r == ' ' && i > 0 && i+1 < len(runes) {
			left, right := runes[i-1], runes[i+1]
			leftHan, rightHan := unicode.Is(unicode.Han, left), unicode.Is(unicode.Han, right)
			const punctuation = "，、；：。！？（）"
			if leftHan && (rightHan || strings.ContainsRune(punctuation, right)) ||
				rightHan && strings.ContainsRune(punctuation, left) {
				continue
			}
		}
		key.WriteRune(r)
	}
	return key.String()
}

// A second occurrence is enough to rule out precise recovery.
func countPDFLayoutQuoteMatches(excerpt, quote string) int {
	start := strings.Index(excerpt, quote)
	if start < 0 {
		return 0
	}
	if strings.Contains(excerpt[start+1:], quote) {
		return 2
	}
	before, _ := utf8.DecodeLastRuneInString(excerpt[:start])
	after, _ := utf8.DecodeRuneInString(excerpt[start+len(quote):])
	first, _ := utf8.DecodeRuneInString(quote)
	last, _ := utf8.DecodeLastRuneInString(quote)
	if unicode.IsDigit(before) && unicode.IsDigit(first) || unicode.IsDigit(last) && unicode.IsDigit(after) {
		return 0
	}
	return 1
}

const maxGroundedEvidencePassages = 8

func groundedPassages(cm *types.ChatManage, registry *modelcontext.Registry) []groundedPassage {
	const maxPassageRunes = 1200
	const maxEvidenceRunes = 5000
	originals := make(map[string]*types.SearchResult)
	for _, row := range GroundedAnswerReferences(cm) {
		originals[row.ID] = row
	}
	type evidenceKey struct{ document, text, sheet, rows string }
	seen := make(map[evidenceKey]bool)
	var chosen []groundedPassage
	add := func(rows []*types.SearchResult, limit int) {
		for _, row := range rows {
			if len(chosen) == limit {
				break
			}
			if row == nil {
				continue
			}
			original := originals[row.ID]
			id := registry.ChunkHandle(row.ID)
			if original == nil || id == "" {
				continue
			}
			text := reranking.CleanPassage(groundedOCRContinuations(original.TableContent(), original.SourceLocators))
			document := original.KnowledgeID
			if document == "" {
				document = original.ID
			}
			passage := groundedPassage{
				ID: id, Title: firstPipelineTitle(original), Text: text,
				Scope: groundingSourceScope(original.Metadata),
			}
			passage.jsonField = strings.EqualFold(filepath.Ext(original.KnowledgeFilename), ".json") &&
				strings.HasPrefix(original.ContextHeader, "JSON path: /")
			passage.pdf = slices.ContainsFunc(original.SourceLocators, func(locator types.SourceLocator) bool {
				return locator.Type == types.SourceLocatorPDF
			})
			if passage.pdf {
				passage.pdfLocators = original.SourceLocators
			}
			if passage.pdf && passage.Scope == "public_reference" {
				passage.Section = groundingSourceLabel(original.ContextHeader)
			}
			if passage.Scope != "" {
				passage.Jurisdiction = groundingSourceLabel(original.Metadata["jurisdiction"])
				passage.Version = groundingSourceLabel(original.Metadata["source_version"])
				if passage.Scope == "public_reference" {
					passage.DocumentKind = groundingDocumentKind(original.Metadata)
				}
				for _, locator := range original.SourceLocators {
					if locator.Type == types.SourceLocatorSheet && locator.RowStart > 0 {
						passage.Sheet = groundingSourceLabel(locator.Sheet)
						passage.Rows = fmt.Sprintf("%d–%d", locator.RowStart, max(locator.RowStart, locator.RowEnd))
						if context := strings.TrimSpace(original.ContextHeader); strings.HasPrefix(context, "Source line ") && strings.Contains(context, " | Record: ") {
							passage.RowContext = groundingSourceLabel(context)
						}
						break
					}
				}
			}
			key := evidenceKey{document, strings.Join(strings.Fields(text), " "), passage.Sheet, passage.Rows}
			if key.text == "" || seen[key] {
				continue
			}
			seen[key] = true
			chosen = append(chosen, passage)
		}
	}
	supplements := cm.GroundedSupplements[:min(len(cm.GroundedSupplements), maxGroundedEvidencePassages)]
	add(cm.RerankResult, maxGroundedEvidencePassages-len(supplements))
	add(supplements, maxGroundedEvidencePassages)
	add(cm.RerankResult, maxGroundedEvidencePassages)

	passages := chosen[:0]
	remaining := maxEvidenceRunes
	passageLimit := maxPassageRunes
	if len(cm.GroundedSupplements) > 1 && len(chosen) > 0 {
		passageLimit = min(passageLimit, maxEvidenceRunes/len(chosen))
	}
	for _, passage := range chosen {
		if remaining <= 0 {
			break
		}
		text := []rune(passage.Text)
		used := min(len(text), passageLimit, remaining)
		truncated := used < len(text)
		text = text[:used]
		passage.Text = string(text)
		if passage.Sheet != "" {
			passage.Cells = groundedSheetCells(passage.ID, passage.Text, truncated)
		}
		passages = append(passages, passage)
		remaining -= len(text)
	}
	return passages
}

// Bound optional operator-authored provenance labels like other prompt data.
func groundingSourceLabel(value string) string {
	label := []rune(strings.Join(strings.Fields(value), " "))
	return string(label[:min(len(label), 80)])
}

var chineseCalendarDate = regexp.MustCompile(`[0-9]{4}[ \t]*(?:\r?\n[ \t]*)?年[ \t]*(?:\r?\n[ \t]*)?[0-9]{1,2}[ \t]*(?:\r?\n[ \t]*)?月[ \t]*(?:\r?\n[ \t]*)?[0-9]{1,2}[ \t]*(?:\r?\n[ \t]*)?日`)

func normalizeEvidence(text string) string {
	text = html.UnescapeString(reranking.CleanPassage(text))
	// The source can spell a visible identifier as sql\_script in Markdown.
	text = strings.NewReplacer("\\_", "_", "`", "").Replace(text)
	// PDF and OCR wrapping may split a date between a number and its unit.
	// Only remove layout spacing inside complete dates, keeping all digits.
	text = chineseCalendarDate.ReplaceAllStringFunc(text, func(date string) string {
		return strings.Join(strings.Fields(date), "")
	})
	text = strings.Join(strings.Fields(joinHanLineWraps(text)), " ")
	// A displayed provision may put its first parenthesized item on a new
	// line after the fullwidth colon. Keep the colon, item and all its text.
	return strings.ReplaceAll(text, "： （", "：（")
}

// joinHanLineWraps removes a physical line wrap inside continuous Chinese
// prose. Paragraph breaks and all characters other than wrapping whitespace
// remain intact, including punctuation and Latin word boundaries.
func joinHanLineWraps(text string) string {
	if !strings.Contains(text, "\n") {
		return text
	}
	var normalized strings.Builder
	normalized.Grow(len(text))
	var previous rune
	runes := []rune(strings.ReplaceAll(text, "\r\n", "\n"))
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if r == '\n' && (unicode.Is(unicode.Han, previous) || strings.ContainsRune("，、；：", previous)) {
			next := i + 1
			for next < len(runes) && (runes[next] == ' ' || runes[next] == '\t') {
				next++
			}
			if next < len(runes) && unicode.Is(unicode.Han, runes[next]) {
				i = next - 1
				continue
			}
		}
		normalized.WriteRune(r)
		previous = r
	}
	return normalized.String()
}

var ocrPageImage = regexp.MustCompile(`\n{2,}!\[[^\]\n]*_page_([1-9][0-9]*)\.jpg\]\(resource://[^)\n]+\)\n{2,}`)

// The scanner inserts its page image between OCR text from consecutive pages.
// Remove that layout boundary only when the adjacent original OCR boxes prove
// which lines meet there. Ordinary paragraph and image boundaries remain.
func groundedOCRContinuations(text string, locators types.SourceLocators) string {
	if len(locators) < 2 {
		return text
	}
	matches := ocrPageImage.FindAllStringSubmatchIndex(text, -1)
	var output strings.Builder
	last := 0
	for _, match := range matches {
		page, err := strconv.Atoi(text[match[2]:match[3]])
		if err != nil {
			continue
		}
		left := text[:match[0]]
		right := text[match[1]:]
		left = strings.TrimSpace(left[strings.LastIndexByte(left, '\n')+1:])
		right, _, _ = strings.Cut(right, "\n")
		right = strings.TrimSpace(right)
		end, _ := utf8.DecodeLastRuneInString(left)
		start, _ := utf8.DecodeRuneInString(right)
		if !unicode.Is(unicode.Han, end) || !unicode.Is(unicode.Han, start) {
			continue
		}
		box := func(p int, line string) (types.SourceLocator, bool) {
			for _, loc := range locators {
				if loc.Type == types.SourceLocatorPDF && loc.Page == p && loc.Mapping == "exact" &&
					loc.SourceHash != "" && len(loc.BBox) == 4 && strings.TrimSpace(loc.Quote) == line {
					return loc, true
				}
			}
			return types.SourceLocator{}, false
		}
		before, beforeOK := box(page, left)
		after, afterOK := box(page+1, right)
		if !beforeOK || !afterOK || before.SourceHash != after.SourceHash {
			continue
		}
		output.WriteString(text[last:match[0]])
		output.WriteByte('\n')
		last = match[1]
	}
	if last == 0 {
		return text
	}
	output.WriteString(text[last:])
	return output.String()
}

var sheetCellBoundary = regexp.MustCompile(`(?:^|,[ \t]*|\n)([A-Z]{1,3}):[ \t]+`)

func groundedSheetCells(sourceID, text string, truncated bool) map[string]string {
	boundaries := sheetCellBoundary.FindAllStringSubmatchIndex(text, -1)
	cells := make(map[string]string)
	for i, boundary := range boundaries {
		end := len(text)
		if i+1 < len(boundaries) {
			end = boundaries[i+1][0]
		} else if truncated {
			break
		}
		excerpt := strings.TrimSpace(text[boundary[2]:end])
		_, value, ok := strings.Cut(excerpt, ":")
		if !ok || strings.TrimSpace(value) == "" || utf8.RuneCountInString(excerpt) > 120 {
			continue
		}
		cells[fmt.Sprintf("@cell:%s:%d", sourceID, i+1)] = excerpt
		if len(cells) == 16 {
			break
		}
	}
	return cells
}

func resolveGroundedCells(claim *groundedClaim, cells map[string]map[string]string, allowed map[string]string, sheetLines map[string][]string) string {
	for i := range claim.Evidence {
		proof := &claim.Evidence[i]
		sourceCells := cells[proof.Source]
		excerpt, ok := sourceCells[proof.Quote]
		if !strings.HasPrefix(proof.Quote, "@cell:") {
			// A short literal is eligible on the same terms as an ID when
			// it names a complete, catalogued cell in this source.
			excerpt = strings.TrimSpace(proof.Quote)
			if len(excerpt) < 12 && slices.Contains(slices.Collect(maps.Values(sourceCells)), excerpt) &&
				strings.Contains(allowed[proof.Source], normalizeEvidence(excerpt)) {
				sheetLines[proof.Source] = append(sheetLines[proof.Source], normalizeEvidence(excerpt))
			}
			continue
		}
		if !ok || !strings.Contains(allowed[proof.Source], normalizeEvidence(excerpt)) {
			return "unknown_sheet_cell"
		}
		proof.Quote = excerpt
		sheetLines[proof.Source] = append(sheetLines[proof.Source], normalizeEvidence(excerpt))
	}
	return ""
}

func validateGroundedEvidenceScope(claim groundedClaim, scopes map[string]string) string {
	switch claim.EvidenceScope {
	case "source":
		return ""
	case "requester_record":
		if slices.ContainsFunc(claim.Evidence, func(proof groundedEvidenceQuote) bool {
			return scopes[proof.Source] == "case_record"
		}) {
			return ""
		}
		return "missing_requester_record"
	default:
		return "invalid_evidence_scope"
	}
}

func validateGroundedClaim(claim groundedClaim, allowed map[string]string, sheetLines map[string][]string) string {
	text := strings.TrimSpace(claim.Text)
	if text == "" {
		return "empty_claim"
	}
	if len(claim.Evidence) == 0 {
		return "missing_evidence"
	}
	for _, proof := range claim.Evidence {
		source, ok := allowed[proof.Source]
		if !ok {
			return "unknown_source"
		}
		excerpt := normalizeEvidence(proof.Quote)
		valid := len(excerpt) >= 12 && strings.Contains(source, excerpt)
		if len(excerpt) < 12 {
			column, value, ok := strings.Cut(excerpt, ": ")
			valid = ok && column != "" && value != "" &&
				strings.Trim(column, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == "" &&
				slices.Contains(sheetLines[proof.Source], excerpt)
		}
		if !valid {
			if len(excerpt) < 12 {
				return "short_excerpt"
			}
			return "excerpt_mismatch"
		}
	}
	if !groundedTransactionReferencesSupported(claim) {
		return "unsupported_transaction_reference"
	}
	// Parked for the generalization rebuild. See docs/architecture/weknora-generalization-handoff.md.
	// if !groundedPaymentDatesSupported(claim) {
	// 	return "unsupported_payment_date"
	// }

	return ""
}

// Match explicitly labelled identifiers. Amounts, dates and unlabelled codes
// can express other facts and cannot establish a transaction reference.
var groundedTransactionReferencePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(?:回单(?:编号|号)|\breceipt\s+(?:number|no\.?|id))` + groundedReferenceValue),
	regexp.MustCompile(`(?i)(?:订单(?:编号|号)|\border\s+(?:number|no\.?|id))` + groundedReferenceValue),
	regexp.MustCompile(`(?i)(?:交易(?:流水号|编号|号)|\btransaction\s+(?:reference|number|no\.?|id))` + groundedReferenceValue),
}

const groundedReferenceValue = `\s*(?:为|是|is\b)?\s*[:：#]?\s*["“]?([A-Z0-9]+(?:[-_./][A-Z0-9]+)*)\b`

func groundedTransactionReferencesSupported(claim groundedClaim) bool {
	for _, pattern := range groundedTransactionReferencePatterns {
		for _, match := range pattern.FindAllStringSubmatch(claim.Text, -1) {
			identifier := match[1]
			if !strings.ContainsAny(identifier, "0123456789") {
				continue
			}
			if !slices.ContainsFunc(claim.Evidence, func(proof groundedEvidenceQuote) bool {
				return slices.ContainsFunc(pattern.FindAllStringSubmatch(proof.Quote, -1), func(match []string) bool {
					return match[1] == identifier
				})
			}) {
				return false
			}
		}
	}
	return true
}

func renderGroundedClaim(claim groundedClaim, registry *modelcontext.Registry) string {
	var line strings.Builder
	line.WriteString(html.EscapeString(strings.TrimSpace(claim.Text)))
	seen := make(map[string]bool, len(claim.Evidence))
	for _, proof := range claim.Evidence {
		excerpt := strings.Join(strings.Fields(proof.Quote), " ")
		handle := registry.VerifiedExcerptHandle(proof.Source, excerpt)
		if handle != "" && !seen[handle] {
			line.WriteString(` <ref id="` + handle + `"/>`)
			seen[handle] = true
		}
	}
	return line.String()
}

// GroundedAnswerReferences returns the originals used for inline citations.
func GroundedAnswerReferences(cm *types.ChatManage) []*types.SearchResult {
	if cm == nil {
		return nil
	}
	// Both ordinary generation and grounded extraction cite the original
	// sources registered in model context, including expanded neighbours.
	return expandCitationSources(orderedPipelineReferences(cm))
}
