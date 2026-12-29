package router

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
	"sync/atomic"
	"testing"
	"time"
)

func TestLiteQueueFIFO55AndDeleteDoesNotBlock(t *testing.T) {
	e := NewSyncTaskExecutor()
	defer e.StopWithin(time.Second)
	release := make(chan struct{})
	order := make(chan string, 55)
	var running, peak atomic.Int32
	e.RegisterHandler(types.TypeDocumentProcess, func(ctx context.Context, task *asynq.Task) error {
		n := running.Add(1)
		defer running.Add(-1)
		if n > peak.Load() {
			peak.Store(n)
		}
		var p struct {
			ID string `json:"knowledge_id"`
		}
		require.NoError(t, json.Unmarshal(task.Payload(), &p))
		order <- p.ID
		if p.ID == "0" {
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		return nil
	})
	for n := 0; n < 55; n++ {
		_, err := e.Enqueue(asynq.NewTask(types.TypeDocumentProcess, []byte(fmt.Sprintf(`{"knowledge_id":"%d"}`, n)), asynq.MaxRetry(0)))
		require.NoError(t, err)
	}
	require.Equal(t, "0", <-order)
	i := NewLiteTaskInspector(e)
	stats, ok, err := i.QueueStats(context.Background())
	require.True(t, ok)
	require.NoError(t, err)
	require.Equal(t, 1, stats[0].Active)
	require.Equal(t, 54, stats[0].Pending)
	maintenance := make(chan struct{})
	e.RegisterHandler(types.TypeKnowledgeListDelete, func(context.Context, *asynq.Task) error { close(maintenance); return nil })
	_, err = e.Enqueue(asynq.NewTask(types.TypeKnowledgeListDelete, nil))
	require.NoError(t, err)
	select {
	case <-maintenance:
	case <-time.After(time.Second):
		t.Fatal("deletion blocked behind embedding")
	}
	p, a, err := i.CancelTasksForKnowledge(context.Background(), "20")
	require.NoError(t, err)
	require.Equal(t, 1, p)
	require.Zero(t, a)
	close(release)
	for n := 1; n < 55; n++ {
		if n == 20 {
			continue
		}
		select {
		case id := <-order:
			require.Equal(t, fmt.Sprint(n), id)
		case <-time.After(time.Second):
			t.Fatal("queue stuck")
		}
	}
	require.Equal(t, int32(1), peak.Load())
}
func TestLiteQueueCancelsActiveAndQueuedWithoutRetry(t *testing.T) {
	e := NewSyncTaskExecutor()
	defer e.StopWithin(time.Second)
	i := NewLiteTaskInspector(e)
	started := make(chan struct{})
	stopped := make(chan struct{})
	var called atomic.Int32
	var failed atomic.Int32
	e.SetFinalFailureHook(func(context.Context, *asynq.Task, error) { failed.Add(1) })
	e.RegisterHandler(types.TypeDocumentProcess, func(ctx context.Context, _ *asynq.Task) error {
		called.Add(1)
		close(started)
		<-ctx.Done()
		close(stopped)
		return ctx.Err()
	})
	for _, id := range []string{"active", "queued"} {
		_, err := e.Enqueue(asynq.NewTask(types.TypeDocumentProcess, []byte(`{"knowledge_id":"`+id+`","knowledge_base_id":"kb"}`)))
		require.NoError(t, err)
	}
	<-started
	canceller := i.(*liteTaskInspector)
	p, a, err := canceller.CancelTasksForKnowledgeBase(context.Background(), "kb", nil, nil)
	require.NoError(t, err)
	require.Equal(t, 1, p)
	require.Equal(t, 1, a)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("active model request was not cancelled")
	}
	e.StopWithin(time.Second)
	require.Equal(t, int32(1), called.Load())
	require.Zero(t, failed.Load())
	ids, err := i.QueuedKnowledgeIDs(context.Background())
	require.NoError(t, err)
	require.Empty(t, ids)
}
