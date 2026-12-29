package types

import (
	"encoding/json"
	"strings"
)

// AppendLinkedFootnotes enriches model input, never the stored source body.
func AppendLinkedFootnotes(body string, metadata JSON) string {
	if strings.TrimSpace(body) == "" || len(metadata) == 0 {
		return body
	}
	var m struct {
		Notes []struct {
			Text string `json:"text"`
		} `json:"linked_pdf_footnotes"`
	}
	if json.Unmarshal(metadata, &m) != nil {
		return body
	}
	seen := map[string]bool{}
	size := 0
	var notes []string
	for _, n := range m.Notes {
		t := strings.TrimSpace(n.Text)
		if t == "" || seen[t] || strings.Contains(body, t) || size+len(t) > 1200 {
			continue
		}
		seen[t] = true
		notes = append(notes, t)
		size += len(t)
	}
	if len(notes) == 0 {
		return body
	}
	return body + "\n\n[Linked PDF footnotes]\n" + strings.Join(notes, "\n")
}

// LinkedFootnoteLocators retains the notes' own PDF regions, separately from
// the unchanged source-body range. Callers append these only to citation views.
func LinkedFootnoteLocators(metadata JSON) SourceLocators {
	var m struct {
		Notes []struct {
			Locators SourceLocators `json:"locators"`
		} `json:"linked_pdf_footnotes"`
	}
	if json.Unmarshal(metadata, &m) != nil {
		return nil
	}
	var out SourceLocators
	for _, n := range m.Notes {
		out = append(out, n.Locators...)
	}
	return out
}
