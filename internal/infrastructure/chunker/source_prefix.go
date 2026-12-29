package chunker

import "strings"

// separateVerifiedSourcePrefixes moves a legacy carried table header out of
// Content only when the entire remaining body exactly matches the declared
// original span. Offset metadata never attributes synthetic context to source.
// Unrecognized transformations stay unchanged rather than guessing alignment.
func separateVerifiedSourcePrefixes(text string, chunks []Chunk) []Chunk {
	source := []rune(text)
	for i := range chunks {
		c := &chunks[i]
		if c.Start < 0 || c.End > len(source) || c.End <= c.Start {
			continue
		}
		body := []rune(c.Content)
		prefixSize := len(body) - (c.End - c.Start)
		if prefixSize <= 0 || string(body[prefixSize:]) != string(source[c.Start:c.End]) {
			continue
		}
		prefix := strings.TrimRight(string(body[:prefixSize]), "\r\n")
		c.Content = string(body[prefixSize:])
		if prefix != "" && c.ContextHeader != prefix {
			if c.ContextHeader == "" {
				c.ContextHeader = prefix
			} else {
				c.ContextHeader += "\n\n" + prefix
			}
		}
	}
	return chunks
}
