package searchutil

import "regexp"

var jsonFieldQueryHints = []struct {
	intent *regexp.Regexp
	field  string
}{
	{regexp.MustCompile(`(?i)\b(document|record|notice) (identifiers?|numbers?)\b|\bidentifiers?\b[^.!?]{0,24}\baction labels?\b`), "document_number"},
	{regexp.MustCompile(`(?i)\baction labels?\b`), "action"},
	{regexp.MustCompile(`(?i)\brecord types?\b`), "type"},
	{regexp.MustCompile(`(?i)\b(take effect|effective date)\b`), "effective_on"},
	{regexp.MustCompile(`(?i)\bcomment (deadline|period clos(e|es|ed))\b`), "comments_close_on"},
	{regexp.MustCompile(`(?i)\bcfr (title|parts?)\b`), "cfr_references"},
}

// RequestedJSONFields maps explicit question wording to indexed JSON keys.
func RequestedJSONFields(query string) []string {
	var fields []string
	for _, hint := range jsonFieldQueryHints {
		if hint.intent.MatchString(query) {
			fields = append(fields, hint.field)
		}
	}
	return fields
}
