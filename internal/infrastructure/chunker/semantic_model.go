package chunker

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

var semanticClient = &http.Client{
	Transport:     sentenceClient.Transport,
	Timeout:       8 * time.Second,
	CheckRedirect: sentenceClient.CheckRedirect,
}

var proseBlockSyntax = regexp.MustCompile(`(?m)^\s*(?:` + "\x60\x60\x60" + `|~~~|\||>|[-*+]\s|\d+[.)]\s|#{1,6}\s|(?:\*{2}|_{2}).+(?:\*{2}|_{2})\s*$)`)
var numberedProcedure = regexp.MustCompile(`(?m)^[ \t]*\d{1,3}[.)、](?:[ \t]+\S|[\p{Han}])`)
var proseAbbreviation = regexp.MustCompile(`(?i)\b(?:no|nos|dr|mr|mrs|ms|prof|fig|figs|e\.g|i\.e|u\.s)\.$`)

// isolateMixedProse splits a coarse Markdown section only where protected
// constructs interrupt its prose. Already classified blocks retain their route.
func isolateMixedProse(source []rune, blocks []autoBlock, limit int) []autoBlock {
	var result []autoBlock
	for _, block := range blocks {
		if block.signal != "markdown_heading" || block.end-block.start <= limit {
			result = append(result, block)
			continue
		}
		pieces := mixedProseRuns(source, block)
		hasLongProse := slices.ContainsFunc(pieces, func(piece autoBlock) bool {
			return piece.kind == "paragraph" && piece.end-piece.start > limit
		})
		_, body, _ := strings.Cut(string(source[block.start:block.end]), "\n")
		hasProtectedBody := proseBlockSyntax.MatchString(body) || slices.ContainsFunc(strings.Split(body, "\n"), func(line string) bool {
			return proseDecoration.MatchString(strings.TrimSpace(line))
		})
		if len(pieces) < 2 || !hasLongProse || !hasProtectedBody || isNumberedProcedure(body) {
			result = append(result, block)
			continue
		}
		result = append(result, pieces...)
	}
	return result
}

func isNumberedProcedure(text string) bool {
	return len(numberedProcedure.FindAllStringIndex(text, 2)) == 2
}

var proseDecoration = regexp.MustCompile(`^(?:-{3,}|_{3,}|\*{3,}|!?\[!?\[|!\[|<!--)`)

func mixedProseRuns(source []rune, block autoBlock) []autoBlock {
	var runs []autoBlock
	var fence markdownFence
	continuation := false
	for start := block.start; start < block.end; {
		end := start
		for end < block.end && source[end] != '\n' {
			end++
		}
		if end < block.end {
			end++
		}
		raw := string(source[start:end])
		trimmed := strings.TrimSpace(raw)
		inFence, _ := fence.consume(raw)
		protected := start == block.start || inFence || proseBlockSyntax.MatchString(trimmed) ||
			proseDecoration.MatchString(trimmed) || (continuation && trimmed != "" && unicode.IsSpace(source[start]))
		if trimmed != "" {
			continuation = protected && start != block.start
		}
		kind, signal := "paragraph", "markdown_section_prose"
		if protected {
			kind, signal = "structure", "markdown_protected_subblock"
		}
		if len(runs) > 0 && (runs[len(runs)-1].kind == kind || trimmed == "") {
			runs[len(runs)-1].end = end
		} else {
			runs = append(runs, autoBlock{start: start, end: end, kind: kind, signal: signal, header: block.header})
		}
		start = end
	}
	return runs
}

func refineAutoProse(body []rune, header string, limit int, cfg SplitterConfig, block autoBlock, original []Chunk,
	decision *AutoDecision, backendFailure *string) []Chunk {
	note := func(strategy, reason string) {
		decision.Attempts = append(decision.Attempts, AutoAttempt{Strategy: strategy, Reason: reason})
	}
	note(decision.Strategy, "initial_candidate")
	prose := string(body)
	proseContent := prose
	if block.signal == "markdown_heading" {
		_, proseContent, _ = strings.Cut(prose, "\n")
	} else if block.kind != "paragraph" {
		note("semantic", "protected_structure")
		return original
	}
	mixedProse := block.signal == "markdown_section_prose"
	if len(body) <= limit || (!mixedProse && len(body) < 2*limit) {
		note("semantic", "body_fits_budget")
		return original
	}
	if proseBlockSyntax.MatchString(proseContent) {
		note("semantic", "remaining_structural_markup")
		return original
	}
	breaks := strictProseBreaks(body)
	hardCut := false
	for _, chunk := range original {
		i, _ := slices.BinarySearch(breaks, chunk.End)
		if chunk.End != len(body) && (i == len(breaks) || breaks[i] != chunk.End) {
			hardCut = true
			break
		}
	}
	if len(breaks) < 4 || (!hardCut && (!mixedProse || len(body) < 2*limit)) {
		note("semantic", "no_difficult_prose_boundary")
		return original
	}
	overlap := min(cfg.ChunkOverlap, limit/2)
	preserveContext := mixedProse
	fallback, forced := sentenceAlignedWindows(body, header, limit, overlap, breaks, nil)
	if preserveContext {
		fallback = retainReferencedSentence(body, fallback, breaks, limit, decision)
	}
	if !forced && validateAuto(body, fallback, cfg.ChunkSize) == "" {
		note("sentence", "valid_local_retry")
		original = fallback
		decision.Strategy = "sentence"
	} else {
		note("sentence", "could_not_avoid_hard_cuts")
	}
	if isNumberedProcedure(proseContent) {
		note("semantic", "preserve_numbered_procedure")
		return original
	}
	reason := *backendFailure
	var scores map[int]float64
	if reason == "" {
		scores, reason = semanticScores(prose, breaks, cfg.SemanticModelURL)
		if reason == "semantic_backend_unavailable" || reason == "semantic_backend_error" {
			*backendFailure = reason
		}
	}
	if reason != "" {
		note("semantic", reason)
		return original
	}
	if len(scores) == 0 {
		note("semantic", "no_effective_topic_cut")
		return original
	}
	candidate, forced := sentenceAlignedWindows(body, header, limit, overlap, breaks, scores)
	if preserveContext {
		candidate = retainReferencedSentence(body, candidate, breaks, limit, decision)
	}
	if forced {
		note("semantic", "no_complete_sentence_window")
		return original
	}
	if invalid := validateAuto(body, candidate, cfg.ChunkSize); invalid != "" {
		note("semantic", invalid)
		return original
	}
	if slices.EqualFunc(candidate, original, func(a, b Chunk) bool {
		return a.Start == b.Start && a.End == b.End
	}) {
		note("semantic", "no_effective_topic_cut")
		return original
	}
	decision.Strategy = "semantic"
	note("semantic", "accepted_topic_cut")
	return candidate
}

// Some follow-up sentences refer back to an object named immediately before
// the boundary. Carry that one complete sentence when both fit the budget.
var dependentSentence = regexp.MustCompile(`(?i)^(?:(?:it|they|this|that|these|those)\s|(?:a|an|the)\s+[^.!?]{1,40}\b(?:on|in|of|from|with) the (?:vehicle|device|system|instrument|equipment|sample|specimen)\b)`)

func retainReferencedSentence(body []rune, chunks []Chunk, breaks []int, limit int, decision *AutoDecision) []Chunk {
	if len(chunks) < 2 {
		return chunks
	}
	result := make([]Chunk, 0, len(chunks))
	result = append(result, chunks[0])
	for i := 1; i < len(chunks); i++ {
		left, right := chunks[i-1], chunks[i]
		cut, aligned := slices.BinarySearch(breaks, right.Start)
		if aligned && cut > 0 && right.Start == left.End && dependentSentence.MatchString(strings.TrimSpace(right.Content)) {
			start := breaks[cut-1]
			if start >= left.Start && right.Start-start <= limit/2 {
				if right.End-start <= limit {
					right.Start = start
					right.Content = string(body[start:right.End])
					decision.Attempts = append(decision.Attempts, AutoAttempt{Strategy: "sentence", Reason: "retained_referent_sentence"})
				} else if cut+1 < len(breaks) && breaks[cut+1] < right.End && breaks[cut+1]-start <= limit {
					// The full window has no room for overlap. Keep just the two linked
					// sentences in a bounded bridge so the original tail stays indexed.
					end := breaks[cut+1]
					result = append(result, Chunk{Start: start, End: end, Content: string(body[start:end]), ContextHeader: right.ContextHeader})
					decision.Attempts = append(decision.Attempts, AutoAttempt{Strategy: "sentence", Reason: "retained_referent_bridge"})
				}
			}
		}
		result = append(result, right)
	}
	return result
}

func strictProseBreaks(body []rune) []int {
	var breaks []int
	for i, r := range body {
		switch r {
		case '.', '!', '?':
			if i+1 < len(body) && !unicode.IsSpace(body[i+1]) {
				continue
			}
			if r == '.' && proseAbbreviation.MatchString(string(body[max(0, i-10):i+1])) {
				continue
			}
		case '\n':
			j := i + 1
			for j < len(body) && (body[j] == ' ' || body[j] == '\t') {
				j++
			}
			if j == len(body) || body[j] != '\n' {
				continue
			}
		case '。', '！', '？':
		default:
			continue
		}
		breaks = append(breaks, i+1)
	}
	return breaks
}

func semanticScores(text string, breaks []int, endpoint string) (map[int]float64, string) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil ||
		(u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
		return nil, "semantic_invalid_local_endpoint"
	}
	if len(text) > 16<<10 || len(breaks) > 96 {
		return nil, "semantic_input_too_large"
	}
	data, _ := json.Marshal(struct {
		Text   string `json:"text"`
		Breaks []int  `json:"breaks"`
	}{text, breaks})
	resp, err := semanticClient.Post(endpoint, "application/json", bytes.NewReader(data))
	if err != nil {
		return nil, "semantic_backend_unavailable"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "semantic_backend_error"
	}
	var scores []float64
	if json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&scores) != nil || len(scores) != len(breaks) {
		return nil, "semantic_invalid_scores"
	}
	for _, score := range scores {
		if math.IsNaN(score) || score < 0 || score > 2 {
			return nil, "semantic_invalid_scores"
		}
	}
	ordered := slices.Clone(scores)
	slices.Sort(ordered)
	median := ordered[len(ordered)/2]
	threshold := max(ordered[3*len(ordered)/4], median+0.06)
	preferred := make(map[int]float64)
	for i, score := range scores {
		if score >= threshold {
			preferred[breaks[i]] = score
		}
	}
	return preferred, ""
}
