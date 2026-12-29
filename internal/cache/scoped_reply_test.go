package cache

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestScopedReplyCacheIsolationAndBudget(t *testing.T) {
	cache := NewScopedReplyCache(2, time.Minute)
	cache.Put("tenant-a:user-a:context-a", "question", "private answer", []float32{1, 0})
	_, _, ok := cache.Find("tenant-b:user-a:context-a", "question", []float32{1, 0}, .9)
	require.False(t, ok)
	_, _, ok = cache.Find("tenant-a:user-b:context-a", "question", []float32{1, 0}, .9)
	require.False(t, ok)
	_, _, ok = cache.Find("tenant-a:user-a:changed-context", "question", []float32{1, 0}, .9)
	require.False(t, ok)
	previous, answer, ok := cache.Find("tenant-a:user-a:context-a", "similar question", []float32{1, 0}, .9)
	require.True(t, ok)
	require.Equal(t, "question", previous)
	require.Equal(t, "private answer", answer)
	cache.Put("scope-2", "some question", "answer", []float32{1, 0})
	cache.Put("scope-3", "some question", "answer", []float32{1, 0})
	_, _, ok = cache.Find("tenant-a:user-a:context-a", "question", nil, .9)
	require.False(t, ok)
}
