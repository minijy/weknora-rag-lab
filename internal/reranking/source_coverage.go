package reranking

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
)

const SourceDescriptorMetadataKey = "retrieval_source_descriptor"

type SourceDescriptor struct {
	CatalogID    string   `json:"catalog_id"`
	Aliases      []string `json:"aliases"`
	ScopeAliases []string `json:"scope_aliases"`
	Topics       []string `json:"topics"`
	Identifiers  []string `json:"identifiers"`
}

var sourceLetterNumber = regexp.MustCompile(`([a-zA-Z])(\d)`)

func normalizedSourceText(s string) string {
	s = sourceLetterNumber.ReplaceAllString(strings.ToLower(s), "$1 $2")
	words := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	kept := words[:0]
	for _, w := range words {
		if w != "no" && w != "number" {
			kept = append(kept, w)
		}
	}
	return strings.Join(kept, " ")
}
func sourceAliasPresent(query, alias string) bool {
	q, a := normalizedSourceText(query), normalizedSourceText(alias)
	if len([]rune(a)) < 2 {
		return false
	}
	for _, r := range a {
		if unicode.Is(unicode.Han, r) {
			return strings.Contains(q, a)
		}
	}
	return strings.Contains(" "+q+" ", " "+a+" ")
}

// Scope a descriptor to the text before the next explicit scope, so a
// reader's country cannot borrow a topic attached to another authority.
func scopedSourceTerm(query, scope, term string, scopes []string) bool {
	q, a := normalizedSourceText(query), normalizedSourceText(scope)
	start := strings.Index(q, a)
	if start < 0 {
		return false
	}
	end := len(q)
	for _, other := range scopes {
		b := normalizedSourceText(other)
		if b == a || !sourceAliasPresent(query, other) {
			continue
		}
		if offset := strings.Index(q[start+len(a):], b); offset >= 0 {
			pos := start + len(a) + offset
			if pos < end {
				end = pos
			}
		}
	}
	return sourceAliasPresent(q[start:end], term)
}

// ResolveNamedSources requires one consistent catalog for every candidate
// document. Missing/stale/ambiguous metadata falls back; no results are filtered.
func ResolveNamedSources(query string, candidates []*types.SearchResult) []types.NamedSourceMatch {
	descriptors := map[string]SourceDescriptor{}
	raws := map[string]string{}
	version := ""
	for _, row := range candidates {
		if row == nil || row.KnowledgeID == "" {
			return nil
		}
		raw := row.Metadata[SourceDescriptorMetadataKey]
		var d SourceDescriptor
		if raw == "" || json.Unmarshal([]byte(raw), &d) != nil || d.CatalogID == "" {
			return nil
		}
		if previous, ok := raws[row.KnowledgeID]; ok && previous != raw {
			return nil
		}
		if version != "" && d.CatalogID != version {
			return nil
		}
		version = d.CatalogID
		descriptors[row.KnowledgeID] = d
		raws[row.KnowledgeID] = raw
	}
	scopes := []string{}
	seenScope := map[string]bool{}
	for _, d := range descriptors {
		for _, a := range d.ScopeAliases {
			if !seenScope[a] {
				scopes = append(scopes, a)
				seenScope[a] = true
			}
		}
	}
	type proposal struct {
		id, kind string
		evidence []string
		key      string
	}
	var proposals []proposal
	for id, d := range descriptors {
		exact := false
		for _, alias := range d.Aliases {
			if len([]rune(normalizedSourceText(alias))) >= 4 && sourceAliasPresent(query, alias) {
				proposals = append(proposals, proposal{id, "exact_alias", []string{alias}, "alias:" + normalizedSourceText(alias)})
				exact = true
				break
			}
		}
		if exact {
			continue
		}
		for _, scope := range d.ScopeAliases {
			if !sourceAliasPresent(query, scope) {
				continue
			}
			found := false
			for _, identifier := range d.Identifiers {
				if scopedSourceTerm(query, scope, identifier, scopes) {
					proposals = append(proposals, proposal{id, "scoped_identifier", []string{scope, identifier}, "id:" + normalizedSourceText(scope) + ":" + normalizedSourceText(identifier)})
					found = true
					break
				}
			}
			if found {
				break
			}
			for _, topic := range d.Topics {
				if scopedSourceTerm(query, scope, topic, scopes) {
					proposals = append(proposals, proposal{id, "scoped_topic", []string{scope, topic}, "topic:" + normalizedSourceText(scope) + ":" + normalizedSourceText(topic)})
					found = true
					break
				}
			}
			if found {
				break
			}
		}
	}
	owners := map[string]map[string]bool{}
	for _, p := range proposals {
		if owners[p.key] == nil {
			owners[p.key] = map[string]bool{}
		}
		owners[p.key][p.id] = true
	}
	var result []types.NamedSourceMatch
	for _, p := range proposals {
		if len(owners[p.key]) == 1 {
			result = append(result, types.NamedSourceMatch{KnowledgeID: p.id, MatchedBy: p.kind, Evidence: p.evidence})
		}
	}
	sort.Slice(result, func(i, j int) bool { return result[i].KnowledgeID < result[j].KnowledgeID })
	return result
}
