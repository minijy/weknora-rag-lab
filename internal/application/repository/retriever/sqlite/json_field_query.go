package sqlite

import (
	"strings"

	"github.com/Tencent/WeKnora/internal/searchutil"
)

// Field phrases match existing JSON path headers alongside ordinary query terms.
func withJSONFieldQueryHints(query, ftsQuery string) string {
	fields := searchutil.RequestedJSONFields(query)
	if len(fields) == 0 {
		return ftsQuery
	}
	var expressions []string
	for _, field := range fields {
		expressions = append(expressions, `"JSON path `+field+`"`)
	}
	return "(" + ftsQuery + ") OR content : (" + strings.Join(expressions, " OR ") + ")"
}
