package rerank

import "fmt"

const SourceCoverageConfigKey = "rerank_source_coverage"

func sourceCoverageConfigured(extra map[string]string) (bool, error) {
	switch extra[SourceCoverageConfigKey] {
	case "", "none":
		return false, nil
	case "named_sources":
		return true, nil
	default:
		return false, fmt.Errorf("invalid %s", SourceCoverageConfigKey)
	}
}
func NamedSourceCoverageFor(model Reranker) bool {
	if declared, ok := model.(interface{ NamedSourceCoverage() bool }); ok {
		return declared.NamedSourceCoverage()
	}
	return false
}
func (r *protocolReranker) NamedSourceCoverage() bool { return r.namedSourceCoverage }
func (r *debugReranker) NamedSourceCoverage() bool    { return NamedSourceCoverageFor(r.inner) }
func (r *langfuseReranker) NamedSourceCoverage() bool { return NamedSourceCoverageFor(r.inner) }
