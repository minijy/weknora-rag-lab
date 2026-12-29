package service

import (
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/types"
	"regexp"
	"sort"
	"strings"
)

var pdfFootnoteLine = regexp.MustCompile(`^\(\s*([a-zA-Z]|[0-9]{1,3})\s*\)\s+(.+)$`)

// Only exact, same-page PDF footnote blocks in the page's lower region
// qualify. Ambiguous markers are never resolved by choosing the first one.
func attachPDFFootnotes(chunks []types.ParsedChunk) {
	type note struct {
		Marker   string               `json:"marker"`
		Text     string               `json:"text"`
		Locators types.SourceLocators `json:"locators"`
	}
	byPage := map[int]map[string][]note{}
	for _, c := range chunks {
		for _, loc := range c.SourceLocators {
			if loc.Type != types.SourceLocatorPDF || loc.Page < 1 || len(loc.BBox) != 4 || loc.BBox[1] < .75 {
				continue
			}
			for _, line := range strings.Split(loc.Quote, "\n") {
				m := pdfFootnoteLine.FindStringSubmatch(strings.TrimSpace(line))
				if m == nil {
					continue
				}
				if byPage[loc.Page] == nil {
					byPage[loc.Page] = map[string][]note{}
				}
				n := note{m[1], strings.TrimSpace(line), types.SourceLocators{loc}}
				duplicate := false
				for _, old := range byPage[loc.Page][m[1]] {
					if old.Text == n.Text {
						duplicate = true
					}
				}
				if !duplicate {
					byPage[loc.Page][m[1]] = append(byPage[loc.Page][m[1]], n)
				}
			}
		}
	}
	for i := range chunks {
		c := &chunks[i]
		if strings.Contains(c.Content, "```") {
			continue
		}
		notes := []note{}
		seen := map[string]bool{}
		size := 0
		for _, loc := range c.SourceLocators {
			if loc.Type != types.SourceLocatorPDF || len(loc.BBox) != 4 || loc.BBox[1] >= .75 {
				continue
			}
			markers := make([]string, 0, len(byPage[loc.Page]))
			for marker := range byPage[loc.Page] {
				markers = append(markers, marker)
			}
			sort.Strings(markers)
			for _, marker := range markers {
				candidates := byPage[loc.Page][marker]
				if len(candidates) != 1 {
					continue
				}
				pattern := regexp.MustCompile(`\(\s*` + regexp.QuoteMeta(marker) + `\s*\)`)
				if !pattern.MatchString(c.Content) {
					continue
				}
				n := candidates[0]
				if seen[n.Text] || strings.Contains(c.Content, n.Text) || size+len(n.Text) > 1200 {
					continue
				}
				seen[n.Text] = true
				notes = append(notes, n)
				size += len(n.Text)
			}
		}
		if len(notes) == 0 {
			continue
		}
		sort.Slice(notes, func(i, j int) bool { return notes[i].Marker < notes[j].Marker })
		metadata := map[string]json.RawMessage{}
		if len(c.Metadata) > 0 && json.Unmarshal(c.Metadata, &metadata) != nil {
			continue
		}
		b, _ := json.Marshal(notes)
		metadata["linked_pdf_footnotes"] = b
		c.Metadata, _ = json.Marshal(metadata)
	}
}
