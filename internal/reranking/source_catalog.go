package reranking

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

var catalogIdentifier = regexp.MustCompile(`(?:^|[^0-9])((?:18|19|20|21)[0-9]{2})[/_-]([0-9]+)(?:$|[^0-9])`)
var catalogWord = regexp.MustCompile(`[a-z]{5,}`)

// BuildSourceCatalog uses the entire authorized catalog, never just retrieved
// candidates. Ambiguous aliases/topics are removed even when their other owner
// did not reach retrieval. Original text and language are never transformed.
func BuildSourceCatalog(rows []*types.Knowledge) map[string]SourceDescriptor {
	result := map[string]SourceDescriptor{}
	stop := " amendment amendments regulation regulations implementing notification notifications rule rules order orders directive directives document documents notice service services source chapter section summary report "
	for _, k := range rows {
		if k == nil {
			continue
		}
		d := SourceDescriptor{}
		seen := map[string]bool{}
		for _, a := range []string{k.Title, strings.TrimSuffix(k.FileName, path.Ext(k.FileName))} {
			a = strings.TrimSpace(a)
			if a != "" && !seen[a] {
				d.Aliases = append(d.Aliases, a)
				seen[a] = true
			}
		}
		u, _ := url.Parse(k.Source)
		if u != nil {
			host := strings.ToLower(u.Hostname())
			if strings.HasSuffix(host, ".gov.cn") {
				d.ScopeAliases = []string{"China", "Chinese", "中国", "中华人民共和国"}
			}
			if strings.HasSuffix(host, ".gov.uk") || host == "legislation.gov.uk" || host == "www.legislation.gov.uk" {
				d.ScopeAliases = []string{"UK", "United Kingdom", "British", "英国"}
			}
			for _, m := range catalogIdentifier.FindAllStringSubmatch(u.Path+"/"+k.FileName, -1) {
				d.Identifiers = append(d.Identifiers, m[1]+"/"+strings.TrimLeft(m[2], "0"))
			}
		}
		if len(d.ScopeAliases) > 0 {
			for _, token := range catalogWord.FindAllString(strings.ToLower(k.FileName), -1) {
				if !strings.Contains(stop, " "+token+" ") {
					d.Topics = append(d.Topics, token)
				}
			}
		}
		result[k.ID] = d
	}
	owners := map[string]map[string]bool{}
	for id, d := range result {
		for _, key := range catalogKeys(d) {
			if owners[key] == nil {
				owners[key] = map[string]bool{}
			}
			owners[key][id] = true
		}
	}
	for id, d := range result {
		aliases := []string{}
		topics := []string{}
		identifiers := []string{}
		for _, a := range d.Aliases {
			if len(owners["alias:"+normalizedSourceText(a)]) == 1 {
				aliases = append(aliases, a)
			}
		}
		scope := strings.Join(d.ScopeAliases, "|")
		for _, a := range d.Topics {
			if len(owners["topic:"+scope+":"+a]) == 1 {
				topics = append(topics, a)
			}
		}
		for _, a := range d.Identifiers {
			if len(owners["identifier:"+scope+":"+a]) == 1 {
				identifiers = append(identifiers, a)
			}
		}
		d.Aliases = uniqueCatalogTerms(aliases)
		d.Topics = uniqueCatalogTerms(topics)
		d.Identifiers = uniqueCatalogTerms(identifiers)
		result[id] = d
	}
	encoded, _ := json.Marshal(result)
	sum := sha256.Sum256(encoded)
	version := hex.EncodeToString(sum[:])
	for id, d := range result {
		d.CatalogID = version
		result[id] = d
	}
	return result
}

func uniqueCatalogTerms(values []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, v := range values {
		if !seen[v] {
			out = append(out, v)
			seen[v] = true
		}
	}
	sort.Strings(out)
	return out
}
func catalogKeys(d SourceDescriptor) []string {
	keys := []string{}
	scope := strings.Join(d.ScopeAliases, "|")
	for _, a := range d.Aliases {
		keys = append(keys, "alias:"+normalizedSourceText(a))
	}
	for _, a := range d.Topics {
		keys = append(keys, "topic:"+scope+":"+a)
	}
	for _, a := range d.Identifiers {
		keys = append(keys, "identifier:"+scope+":"+a)
	}
	return keys
}
