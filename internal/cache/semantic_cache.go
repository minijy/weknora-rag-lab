package cache

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/models/embedding"
)

// SemanticCache implements embedding-based similarity matching for query caching
type SemanticCache struct {
	mu           sync.RWMutex
	cache        map[string]*cacheEntry
	embedder     embedding.Embedder
	simThreshold float64
	ttl          time.Duration
	maxSize      int
}

// cacheEntry represents a single cache entry with embedding and result
type cacheEntry struct {
	query        string
	queryEmbed   []float32
	result       string
	resultEmbed  []float32
	createdAt    time.Time
	lastAccessed time.Time
}

// SemanticCacheConfig configures the semantic cache
type SemanticCacheConfig struct {
	Embedder     embedding.Embedder
	SimThreshold float64 // Similarity threshold for match (default: 0.85)
	TTL          time.Duration
	MaxSize      int
}

// NewSemanticCache creates a new semantic cache instance
func NewSemanticCache(config SemanticCacheConfig) *SemanticCache {
	if config.SimThreshold == 0 {
		config.SimThreshold = 0.85
	}
	if config.TTL == 0 {
		config.TTL = 1 * time.Hour
	}
	if config.MaxSize == 0 {
		config.MaxSize = 10000
	}
	if config.Embedder == nil {
		return nil
	}

	return &SemanticCache{
		cache:        make(map[string]*cacheEntry),
		embedder:     config.Embedder,
		simThreshold: config.SimThreshold,
		ttl:          config.TTL,
		maxSize:      config.MaxSize,
	}
}

// EmbedAndCache embeds a query and caches it with the result
func (sc *SemanticCache) EmbedAndCache(ctx context.Context, query, result string) error {
	embeddings, err := sc.embedder.BatchEmbed(ctx, []string{query, result})
	if err != nil {
		return fmt.Errorf("failed to embed query and result: %w", err)
	}

	if len(embeddings) < 2 {
		return fmt.Errorf("expected 2 embeddings, got %d", len(embeddings))
	}

	sc.mu.Lock()
	defer sc.mu.Unlock()

	// Evict oldest entry if cache is full
	if len(sc.cache) >= sc.maxSize {
		sc.evictOldest()
	}

	entry := &cacheEntry{
		query:        query,
		queryEmbed:   embeddings[0],
		result:       result,
		resultEmbed:  embeddings[1],
		createdAt:    time.Now(),
		lastAccessed: time.Now(),
	}

	// Use query hash as key for exact match lookup
	key := sc.generateKey(query)
	sc.cache[key] = entry

	return nil
}

// Search finds cached results by semantic similarity
func (sc *SemanticCache) Search(ctx context.Context, query string) (string, bool) {
	result, _, ok := sc.SearchWithHybridMode(ctx, query)
	return result, ok
}

// SearchWithHybridMode checks exact matches first and embeds outside the lock.
func (sc *SemanticCache) SearchWithHybridMode(ctx context.Context, query string) (string, float64, bool) {
	sc.mu.RLock()
	entry := sc.cache[sc.generateKey(query)]
	if entry != nil && !sc.isExpired(entry) {
		result := entry.result
		sc.mu.RUnlock()
		return result, 1, true
	}
	sc.mu.RUnlock()

	vectors, err := sc.embedder.BatchEmbed(ctx, []string{query})
	if err != nil || len(vectors) != 1 {
		return "", 0, false
	}

	sc.mu.RLock()
	defer sc.mu.RUnlock()
	bestScore := 0.0
	var result string
	for _, candidate := range sc.cache {
		if !sc.isExpired(candidate) {
			score := cosineSimilarity(vectors[0], candidate.queryEmbed)
			if score > bestScore {
				result, bestScore = candidate.result, score
			}
		}
	}
	return result, bestScore, result != "" && bestScore >= sc.simThreshold
}

// cosineSimilarity computes cosine similarity between two embeddings
func cosineSimilarity(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}

	var dot, normA, normB float64
	for i := 0; i < len(a); i++ {
		dot += float64(a[i]) * float64(b[i])
		normA += float64(a[i]) * float64(a[i])
		normB += float64(b[i]) * float64(b[i])
	}

	if normA == 0 || normB == 0 {
		return 0
	}

	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

// isExpired checks if an entry has exceeded its TTL
func (sc *SemanticCache) isExpired(entry *cacheEntry) bool {
	return time.Since(entry.createdAt) > sc.ttl
}

// evictOldest removes the oldest cache entry
func (sc *SemanticCache) evictOldest() {
	var oldestKey string
	var oldestTime time.Time

	for key, entry := range sc.cache {
		if oldestTime.IsZero() || entry.createdAt.Before(oldestTime) {
			oldestKey = key
			oldestTime = entry.createdAt
		}
	}

	if oldestKey != "" {
		delete(sc.cache, oldestKey)
	}
}

// generateKey generates a hash key for exact matching
func (sc *SemanticCache) generateKey(query string) string {
	return fmt.Sprintf("exact:%s", strings.ToLower(strings.TrimSpace(query)))
}

// Clear removes all entries from the cache
func (sc *SemanticCache) Clear() {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.cache = make(map[string]*cacheEntry)
}

// Size returns the current number of entries in the cache
func (sc *SemanticCache) Size() int {
	sc.mu.RLock()
	defer sc.mu.RUnlock()
	return len(sc.cache)
}

// Cleanup removes expired entries from the cache
func (sc *SemanticCache) Cleanup() {
	sc.mu.Lock()
	defer sc.mu.Unlock()

	for key, entry := range sc.cache {
		if sc.isExpired(entry) {
			delete(sc.cache, key)
		}
	}
}

// Export exports cache entries as JSON
func (sc *SemanticCache) Export() ([]byte, error) {
	sc.mu.RLock()
	defer sc.mu.RUnlock()

	data := make([]map[string]interface{}, 0, len(sc.cache))
	for key, entry := range sc.cache {
		data = append(data, map[string]interface{}{
			"key":         key,
			"query":       entry.query,
			"result":      entry.result,
			"created_at":  entry.createdAt,
			"last_access": entry.lastAccessed,
		})
	}

	return json.MarshalIndent(data, "", "  ")
}
