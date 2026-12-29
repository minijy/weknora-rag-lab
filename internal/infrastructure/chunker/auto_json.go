package chunker

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

type jsonScope struct {
	start    int
	path     string
	children []jsonScope
}

func jsonFenceInfo(text string) bool {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	return strings.EqualFold(strings.TrimSpace(strings.TrimLeft(line, "`~")), "json")
}

func autoJSONBlocks(source []rune, blocks []autoBlock, budget int) []autoBlock {
	out := make([]autoBlock, 0, len(blocks))
	for _, block := range blocks {
		if block.kind != "literal" {
			out = append(out, block)
			continue
		}
		text := string(source[block.start:block.end])
		if !jsonFenceInfo(text) {
			out = append(out, block)
			continue
		}
		open, rest, _ := strings.Cut(text, "\n")
		rest = strings.TrimRight(rest, "\r\n \t")
		at := strings.LastIndexByte(rest, '\n')
		if at < 0 {
			out = append(out, block)
			continue
		}
		payload, closing := rest[:at], rest[at+1:]
		var fence markdownFence
		fence.consume(open)
		_, closed := fence.consume(closing)
		if !closed || !json.Valid([]byte(payload)) {
			out = append(out, block)
			continue
		}

		decoder := json.NewDecoder(strings.NewReader(payload))
		decoder.UseNumber()
		root, err := readJSONScope(decoder, payload, "", 0, 0)
		if err != nil || len(root.children) == 0 {
			out = append(out, block)
			continue
		}
		context := geoJSONScopeContext(payload, budget)
		scopes := jsonCutScopes(root, len(payload), budget, 0)
		if len(scopes) == 0 {
			out = append(out, block)
			continue
		}
		lastByte, offset, start := 0, block.start+utf8.RuneCountInString(open)+1, block.start
		header := mergeBreadcrumbs(mergeBreadcrumbs(block.header, "JSON path: /"), context)
		for _, scope := range scopes {
			offset += utf8.RuneCountInString(payload[lastByte:scope.start])
			lastByte = scope.start
			if offset > start {
				out = append(out, autoBlock{start: start, end: offset, kind: "literal", signal: "json_field_path", header: header})
			}
			start = offset
			header = mergeBreadcrumbs(mergeBreadcrumbs(block.header, "JSON path: "+scope.path), context)
		}
		out = append(out, autoBlock{start: start, end: block.end, kind: "literal", signal: "json_field_path", header: header})
	}
	return out
}

func readJSONScope(dec *json.Decoder, data, path string, start, depth int) (jsonScope, error) {
	node := jsonScope{start: start, path: path}
	token, err := dec.Token()
	if err != nil {
		return node, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return node, nil
	}
	if depth >= 80 {
		return node, errors.New("JSON path depth exceeds limit")
	}
	for index := 0; dec.More(); index++ {
		offset := int(dec.InputOffset())
		for offset < len(data) && strings.ContainsRune(", \r\n\t", rune(data[offset])) {
			offset++
		}
		key := strconv.Itoa(index)
		if delim == '{' {
			value, err := dec.Token()
			if err != nil {
				return node, err
			}
			key = value.(string)
		}
		field := strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
		quoted := strconv.Quote(field)
		field = quoted[1 : len(quoted)-1]
		lineStart := strings.LastIndexByte(data[:offset], '\n') + 1
		if strings.TrimSpace(data[lineStart:offset]) != "" {
			lineStart = offset
		}
		child, err := readJSONScope(dec, data, path+"/"+field, lineStart, depth+1)
		if err != nil {
			return node, err
		}
		node.children = append(node.children, child)
	}
	_, err = dec.Token()
	return node, err
}

func jsonCutScopes(root jsonScope, end, budget, depth int) []jsonScope {
	var cuts []jsonScope
	for i, child := range root.children {
		next := end
		if i+1 < len(root.children) {
			next = root.children[i+1].start
		}
		size := next - child.start
		minSize := min(68, budget/5)
		if depth > 1 {
			minSize = max(minSize, budget/2)
		}
		if size < minSize && (depth != 0 || len(root.children) > max(4, budget/16)) {
			continue
		}
		// Prefer a containing object or named member to many isolated property
		// snippets. Very large objects can still contribute nested scopes.
		if size > budget && (depth == 0 || size > 2*budget) {
			nested := jsonCutScopes(child, next, budget, depth+1)
			if len(nested) > 0 {
				if nested[0].start-child.start <= minSize {
					nested[0].start = child.start
				} else {
					cuts = append(cuts, child)
				}
				cuts = append(cuts, nested...)
				continue
			}
		}
		cuts = append(cuts, child)
	}
	return cuts
}

// Expose only short, directly sourced identity fields from one feature fence.
// The original JSON, including geometry and longer properties, remains indexed.
func geoJSONScopeContext(payload string, budget int) string {
	var document struct {
		Features map[string]struct {
			Type       string
			Properties struct {
				Mag   json.Number
				Place string
			}
		}
	}
	if json.Unmarshal([]byte(payload), &document) != nil || len(document.Features) != 1 {
		return ""
	}
	for key, feature := range document.Features {
		index, err := strconv.Atoi(key)
		if err != nil || index < 0 || strconv.Itoa(index) != key ||
			feature.Type != "Feature" || feature.Properties.Mag == "" || feature.Properties.Place == "" {
			return ""
		}
		value := "Feature path: /features/" + key + "\nmag: " + feature.Properties.Mag.String() + "; place: " +
			strings.Join(strings.Fields(feature.Properties.Place), " ")
		if runeLen(value) > min(budget/4, 160) {
			return ""
		}
		return value
	}
	return ""
}
