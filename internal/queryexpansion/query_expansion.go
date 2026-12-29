package queryexpansion

import (
	"context"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/llm"
	"github.com/Tencent/WeKnora/internal/logger"
)

// ExpansionStrategy defines the strategy for query expansion
type ExpansionStrategy int

const (
	StrategyBasic        ExpansionStrategy = iota // Basic keyword-based expansion
	StrategyLLM                                  // LLM-based expansion
	StrategySynonym                              // Synonym-based expansion
	StrategyHybrid                               // Hybrid strategy combining multiple approaches
)

// Config configures the query expansion behavior
type Config struct {
	Strategy       ExpansionStrategy `json:"strategy"`
	MaxExpansions  int               `json:"max_expansions"`  // Maximum number of expanded queries
	MinConfidence  float64           `json:"min_confidence"`  // Minimum confidence for expansion terms
	Language       string            `json:"language"`        // Language for expansion (en, zh, etc.)
	UseSynonyms    bool              `json:"use_synonyms"`    // Whether to use synonym expansion
	UseRelated     bool              `json:"use_related"`     // Whether to use related terms
}

// DefaultConfig returns the default configuration
func DefaultConfig() Config {
	return Config{
		Strategy:      StrategyLLM,
		MaxExpansions: 3,
		MinConfidence: 0.5,
		Language:      "en",
		UseSynonyms:   true,
		UseRelated:    true,
	}
}

// ExpandedQuery represents an expanded version of the original query
type ExpandedQuery struct {
	OriginalQuery  string   `json:"original_query"`
	ExpandedQuery  string   `json:"expanded_query"`
	Confidence     float64  `json:"confidence"`
	ExpansionType  string   `json:"expansion_type"` // "synonym", "related", "llm", etc.
	TermsAdded     []string `json:"terms_added,omitempty"`
	TermsRemoved   []string `json:"terms_removed,omitempty"`
}

// QueryExpander handles query expansion for improved retrieval
type QueryExpander struct {
	config Config
	llm    llm.LLM
}

// New creates a new query expander
func New(config Config, llm llm.LLM) *QueryExpander {
	if config.MaxExpansions == 0 {
		config.MaxExpansions = 3
	}
	if config.MinConfidence == 0 {
		config.MinConfidence = 0.5
	}
	if config.Language == "" {
		config.Language = "en"
	}
	return &QueryExpander{
		config: config,
		llm:    llm,
	}
}

// Expand expands the input query and returns a list of expanded queries
func (q *QueryExpander) Expand(ctx context.Context, query string) ([]ExpandedQuery, error) {
	logger.Debugf(ctx, "expanding query: %s with strategy: %d", query, q.config.Strategy)

	switch q.config.Strategy {
	case StrategyLLM:
		return q.expandWithLLM(ctx, query)
	case StrategySynonym:
		return q.expandWithSynonyms(ctx, query)
	case StrategyHybrid:
		return q.expandHybrid(ctx, query)
	default:
		// StrategyBasic
		return q.expandBasic(ctx, query)
	}
}

// expandWithLLM uses LLM to generate query expansions
func (q *QueryExpander) expandWithLLM(ctx context.Context, query string) ([]ExpandedQuery, error) {
	prompt := q.buildLLMPrompt(query)

	// Call LLM to get expanded queries
	response, err := q.llm.Generate(ctx, prompt)
	if err != nil {
		return nil, fmt.Errorf("failed to generate query expansions: %w", err)
	}

	// Parse LLM response
	expansions := q.parseLLMResponse(query, response.Text)

	logger.Debugf(ctx, "generated %d expanded queries via LLM", len(expansions))
	return expansions, nil
}

// buildLLMPrompt builds the prompt for LLM-based query expansion
func (q *QueryExpander) buildLLMPrompt(query string) string {
	language := q.config.Language
	if language == "zh" || language == "zh-CN" {
		return fmt.Sprintf(`你是一个搜索查询优化专家。请为以下查询生成3个不同的扩展版本，每个扩展应该：
1. 保持原始查询的核心意图
2. 添加相关术语或同义词
3. 使查询更具体或更全面

原始查询: %s

请以JSON数组格式返回结果，每个元素包含:
- "expanded": 扩展后的查询
- "confidence": 置信度 (0-1)
- "type": 扩展类型 ("synonym", "related", "specific", "comprehensive")

例如:
[{"expanded": "...", "confidence": 0.8, "type": "synonym"}]`, query)
	}

	return fmt.Sprintf(`You are a search query optimization expert. Please generate 3 different expanded versions of the following query, where each expansion should:
1. Preserve the core intent of the original query
2. Add relevant terms or synonyms
3. Make the query more specific or comprehensive

Original query: %s

Please return results as a JSON array, where each element contains:
- "expanded": the expanded query
- "confidence": confidence score (0-1)
- "type": expansion type ("synonym", "related", "specific", "comprehensive")

Example:
[{"expanded": "...", "confidence": 0.8, "type": "synonym"}]`, query)
}

// parseLLMResponse parses the LLM response into expanded queries
func (q *QueryExpander) parseLLMResponse(original string, response string) []ExpandedQuery {
	// Try to parse JSON response
	// For now, return a simplified version
	// In production, use proper JSON parsing

	var expansions []ExpandedQuery

	// If response contains multiple lines, treat each as an expansion
	lines := strings.Split(strings.TrimSpace(response), "\n")
	count := 0

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "[") || strings.HasPrefix(line, "]") {
			continue
		}

		if count >= q.config.MaxExpansions {
			break
		}

		expansions = append(expansions, ExpandedQuery{
			OriginalQuery: original,
			ExpandedQuery: line,
			Confidence:    0.7 + float64(q.config.MaxExpansions-count)*0.05,
			ExpansionType: "llm",
		})
		count++
	}

	// If no expansions parsed, return original with low confidence
	if len(expansions) == 0 {
		expansions = []ExpandedQuery{
			{
				OriginalQuery:  original,
				ExpandedQuery:  original,
				Confidence:     0.5,
				ExpansionType:  "none",
			},
		}
	}

	return expansions
}

// expandBasic uses basic keyword-based expansion (no expansion, just returns original)
func (q *QueryExpander) expandBasic(ctx context.Context, query string) ([]ExpandedQuery, error) {
	logger.Debugf(ctx, "using basic expansion strategy for query: %s", query)
	return []ExpandedQuery{
		{
			OriginalQuery:  query,
			ExpandedQuery:  query,
			Confidence:     1.0,
			ExpansionType:  "none",
		},
	}, nil
}

// expandWithSynonyms uses synonym-based expansion
func (q *QueryExpander) expandWithSynonyms(ctx context.Context, query string) ([]ExpandedQuery, error) {
	// Get synonyms for query terms
	terms := strings.Fields(query)
	expansions := make([]ExpandedQuery, 0, len(terms))

	for _, term := range terms {
		synonyms := q.getSynonyms(term)
		for _, synonym := range synonyms {
			expanded := strings.ReplaceAll(query, term, synonym)
			expansions = append(expansions, ExpandedQuery{
				OriginalQuery: query,
				ExpandedQuery: expanded,
				Confidence:    0.7,
				ExpansionType: "synonym",
				TermsAdded:    []string{synonym},
				TermsRemoved:  []string{term},
			})
		}
	}

	// If no synonyms found, return original
	if len(expansions) == 0 {
		expansions = []ExpandedQuery{
			{
				OriginalQuery:  query,
				ExpandedQuery:  query,
				Confidence:     0.5,
				ExpansionType:  "none",
			},
		}
	}

	return expansions, nil
}

// getSynonyms returns synonyms for a term (placeholder implementation)
func (q *QueryExpander) getSynonyms(term string) []string {
	// This is a placeholder - in production, use a properthesaurus API or library
	synonymMap := map[string][]string{
		"computer":     {"computer", "pc", "personal computer", "desktop"},
		"ai":           {"ai", "artificial intelligence", "machine learning", "ml"},
		"machine":      {"machine", "equipment", "device"},
		"learning":     {"learning", "education", "training"},
		"search":       {"search", "query", "lookup", "find"},
		"retrieval":    {"retrieval", "retrieving", "fetching", "getting"},
		"vector":       {"vector", "embedding", "numerical"},
		"database":     {"database", "db", "repository", "store"},
		"document":     {"document", "doc", "file", "paper"},
		"text":         {"text", "content", "writing", "words"},
		"chat":         {"chat", "conversation", "dialogue", "message"},
		"response":     {"response", "reply", "answer"},
		"relevance":    {"relevance", "relevant", "relatedness"},
		"accuracy":     {"accuracy", "correctness", "precision"},
		"performance":  {"performance", "efficiency", "speed"},
	}

	// Return synonyms if found (case-insensitive)
	termLower := strings.ToLower(term)
	if synonyms, ok := synonymMap[termLower]; ok {
		return synonyms
	}

	// Return empty slice if no synonyms found
	return []string{}
}

// expandHybrid combines multiple expansion strategies
func (q *QueryExpander) expandHybrid(ctx context.Context, query string) ([]ExpandedQuery, error) {
	var allExpansions []ExpandedQuery

	// Get LLM expansions
	llmExpansions, _ := q.expandWithLLM(ctx, query)
	allExpansions = append(allExpansions, llmExpansions...)

	// Get synonym expansions
	synonymExpansions, _ := q.expandWithSynonyms(ctx, query)
	allExpansions = append(allExpansions, synonymExpansions...)

	// Remove duplicates and keep highest confidence
	return q.deduplicateExpansions(allExpansions), nil
}

// deduplicateExpansions removes duplicate expansions keeping highest confidence
func (q *QueryExpander) deduplicateExpansions(expansions []ExpandedQuery) []ExpandedQuery {
	seen := make(map[string]*ExpandedQuery)
	result := make([]ExpandedQuery, 0)

	for _, exp := range expansions {
		key := strings.ToLower(exp.ExpandedQuery)
		if existing, ok := seen[key]; ok {
			if exp.Confidence > existing.Confidence {
				seen[key] = &exp
			}
		} else {
			seen[key] = &exp
		}
	}

	for _, exp := range seen {
		if exp != nil {
			result = append(result, *exp)
		}
	}

	// Limit to max expansions
	if len(result) > q.config.MaxExpansions {
		result = result[:q.config.MaxExpansions]
	}

	return result
}

// ExpandForRetrieval expands a query for retrieval purposes
func (q *QueryExpander) ExpandForRetrieval(ctx context.Context, query string) ([]string, error) {
	expansions, err := q.Expand(ctx, query)
	if err != nil {
		return nil, err
	}

	// Return just the expanded query strings
	result := make([]string, len(expansions))
	for i, exp := range expansions {
		result[i] = exp.ExpandedQuery
	}
	return result, nil
}

// ExpandWithMetadata expands a query and returns full metadata
func (q *QueryExpander) ExpandWithMetadata(ctx context.Context, query string) ([]ExpandedQuery, error) {
	return q.Expand(ctx, query)
}
