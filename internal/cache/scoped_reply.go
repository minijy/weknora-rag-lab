package cache

import (
	"math"
	"sync"
	"time"
)

// ScopedReplyCache is bounded across all tenants and callers. Scope must be
// derived after authorization and after building the prompt evidence.
type ScopedReplyCache struct {
	mu      sync.Mutex
	entries []scopedReply
	limit   int
	ttl     time.Duration
}

type scopedReply struct {
	scope, query, answer string
	vector               []float32
	expires              time.Time
}

func NewScopedReplyCache(limit int, ttl time.Duration) *ScopedReplyCache {
	return &ScopedReplyCache{limit: limit, ttl: ttl}
}

// Find returns a candidate with its original question. Callers must verify
// semantic equivalence before serving a non-exact match.
func (c *ScopedReplyCache) Find(scope, query string, vector []float32, threshold float64) (string, string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	var best *scopedReply
	bestScore := threshold
	for i := range c.entries {
		entry := &c.entries[i]
		if entry.scope != scope || !now.Before(entry.expires) {
			continue
		}
		if entry.query == query {
			return entry.query, entry.answer, true
		}
		if score := cosineSimilarity(vector, entry.vector); !math.IsNaN(score) && score >= bestScore {
			best, bestScore = entry, score
		}
	}
	if best == nil {
		return "", "", false
	}
	return best.query, best.answer, true
}

func (c *ScopedReplyCache) Put(scope, query, answer string, vector []float32) {
	if c.limit <= 0 || c.ttl <= 0 || scope == "" || query == "" || answer == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.entries = deleteExpiredOrReplaced(c.entries, scope, query, now)
	if len(c.entries) >= c.limit {
		c.entries = append(c.entries[:0], c.entries[1:]...)
	}
	c.entries = append(c.entries, scopedReply{scope, query, answer, append([]float32(nil), vector...), now.Add(c.ttl)})
}

func deleteExpiredOrReplaced(entries []scopedReply, scope, query string, now time.Time) []scopedReply {
	kept := entries[:0]
	for _, entry := range entries {
		if now.Before(entry.expires) && (entry.scope != scope || entry.query != query) {
			kept = append(kept, entry)
		}
	}
	clear(entries[len(kept):])
	return kept
}
