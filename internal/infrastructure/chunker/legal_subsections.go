package chunker

import (
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
)

var (
	legalNumberedHeading = regexp.MustCompile(`(?m)^§[\p{Zs}\t]+[0-9]+(?:\.[0-9]+)+[\p{Zs}\t]+[^\n]+$`)
	legalLetteredClause  = regexp.MustCompile(`(?m)^\([a-z]\)[ \t]+`)
	legalExceptionStart  = regexp.MustCompile(`(?i),\s+(except\b|unless\b|provided that\b)`)
)

// Keep a bounded, verbatim window across adjacent lettered subsections of
// an explicitly numbered rule. All existing chunks remain searchable. The
// supplemental window must end at a sentence boundary in the next clause.
func retainLegalSubsectionWindows(source []rune, children []ChildChunk, budget int) []ChildChunk {
	document := string(source)
	sections := legalNumberedHeading.FindAllStringIndex(document, -1)
	var additions []ChildChunk
	lastByte, sectionStart := 0, 0
	for i, heading := range sections {
		sectionStart += runeLen(document[lastByte:heading[0]])
		lastByte = heading[0]
		end := len(document)
		if i+1 < len(sections) {
			end = sections[i+1][0]
		}
		body := document[heading[0]:end]
		title := document[heading[0]:heading[1]]
		clauses := legalLetteredClause.FindAllStringIndex(body, -1)
		// A physical line wrap in a numbered rule can split a single
		// sentence across chunks. Keep the complete original sentence as
		// an additional window when it fits, without changing existing cuts.
		offset := sectionStart
		for _, paragraph := range strings.Split(body, "\n\n") {
			runes := []rune(paragraph)
			start := 0
			for end, char := range runes {
				if !strings.ContainsRune(".!?", char) || end+1 < len(runes) && !unicode.IsSpace(runes[end+1]) {
					continue
				}
				for start < end && unicode.IsSpace(runes[start]) {
					start++
				}
				sentence := runes[start : end+1]
				if len(sentence) <= budget && len(sentence) >= 60 &&
					unicode.IsUpper(sentence[0]) && slices.Contains(sentence, '\n') &&
					!legalWindowAlreadyCoveredOrProtected(children, offset+start, offset+end+1) {
					additions = append(additions, legalSourceWindow(source, title, "wrapped_legal_sentence", offset+start, offset+end+1, budget))
				}
				start = end + 1
			}
			offset += len(runes) + 2
		}
		previousByte, clauseStart := 0, sectionStart
		for j := 0; j+1 < len(clauses); j++ {
			left, right := clauses[j][0], clauses[j+1][0]
			clauseStart += runeLen(body[previousByte:left])
			previousByte = left
			if body[right+1] != body[left+1]+1 {
				continue
			}
			rightEnd := len(body)
			if j+2 < len(clauses) {
				rightEnd = clauses[j+2][0]
			}
			following := []rune(strings.TrimSpace(body[right:rightEnd]))
			last := firstLegalSubstantiveSentence(following)
			if last == 0 {
				continue
			}
			leading := body[left:right]
			windowEnd := clauseStart + runeLen(leading) + last
			windowStart := clauseStart
			if windowEnd-windowStart > budget {
				// An express exception is a meaningful start when preserving
				// the entire previous subsection would exceed the budget.
				for _, exception := range legalExceptionStart.FindAllStringSubmatchIndex(leading, -1) {
					start := clauseStart + runeLen(leading[:exception[2]])
					if windowEnd-start <= budget {
						windowStart = start
						break
					}
				}
			}
			if windowEnd-windowStart > budget || legalWindowAlreadyCoveredOrProtected(children, windowStart, windowEnd) {
				continue
			}
			additions = append(additions, legalSourceWindow(source, title, "adjacent_legal_subsections", windowStart, windowEnd, budget))
		}
	}
	if len(additions) == 0 {
		return children
	}
	children = append(children, additions...)
	sort.SliceStable(children, func(i, j int) bool { return children[i].Start < children[j].Start })
	for i := range children {
		children[i].Seq = i
	}
	return children
}

func legalWindowAlreadyCoveredOrProtected(children []ChildChunk, start, end int) bool {
	return slices.ContainsFunc(children, func(chunk ChildChunk) bool {
		if chunk.Start <= start && chunk.End >= end {
			return true
		}
		if chunk.AutoDecision == nil || chunk.Start >= end || chunk.End <= start {
			return false
		}
		return chunk.AutoDecision.Strategy == "literal" || chunk.AutoDecision.Strategy == "table_row"
	})
}

func legalSourceWindow(source []rune, title, signal string, start, end, budget int) ChildChunk {
	return ChildChunk{Chunk: Chunk{
		Start: start, End: end, Content: string(source[start:end]),
		ContextHeader: compactProseHeader(title, budget-(end-start)-2),
		AutoDecision:  &AutoDecision{Strategy: "structure", Signal: signal},
	}, ParentIndex: -1}
}

func firstLegalSubstantiveSentence(text []rune) int {
	for i, char := range text {
		if i >= 60 && (char == '.' || char == '!' || char == '?') &&
			(i+1 == len(text) || unicode.IsSpace(text[i+1])) {
			return i + 1
		}
	}
	return 0
}
