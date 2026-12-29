package router

import (
	"context"
	"encoding/json"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
)

type liteQueuedTask struct {
	ctx                 context.Context
	cancel              context.CancelFunc
	ready               chan struct{}
	lane, knowledge, kb string
	active              bool
}

// Ingestion is FIFO with one active document in CPU-only Lite deployments.
// Enrichment has its own lane; deletion never waits behind model work.
func liteLane(kind string) string {
	switch kind {
	case types.TypeDocumentProcess, types.TypeManualProcess:
		return "documents"
	case types.TypeKnowledgePostProcess, types.TypeQuestionGeneration, types.TypeSummaryGeneration, types.TypeDataTableSummary:
		return "enrichment"
	}
	return ""
}
func (e *SyncTaskExecutor) queueLiteTaskLocked(task *asynq.Task) *liteQueuedTask {
	ctx, cancel := context.WithCancel(context.Background())
	q := &liteQueuedTask{ctx: ctx, cancel: cancel, ready: make(chan struct{}), lane: liteLane(task.Type())}
	var payload struct {
		Knowledge string `json:"knowledge_id"`
		KB        string `json:"knowledge_base_id"`
	}
	_ = json.Unmarshal(task.Payload(), &payload)
	q.knowledge, q.kb = payload.Knowledge, payload.KB
	if e.liveTasks == nil {
		e.liveTasks = map[*liteQueuedTask]struct{}{}
		e.lanes = map[string][]*liteQueuedTask{}
		e.busy = map[string]bool{}
	}
	e.liveTasks[q] = struct{}{}
	if q.lane == "" {
		q.active = true
		close(q.ready)
	} else {
		e.lanes[q.lane] = append(e.lanes[q.lane], q)
		e.dispatchLiteLocked(q.lane)
	}
	return q
}
func (e *SyncTaskExecutor) dispatchLiteLocked(lane string) {
	if e.busy[lane] || e.closed {
		return
	}
	for len(e.lanes[lane]) > 0 {
		q := e.lanes[lane][0]
		e.lanes[lane] = e.lanes[lane][1:]
		if q.ctx.Err() != nil {
			continue
		}
		q.active = true
		e.busy[lane] = true
		close(q.ready)
		return
	}
}
func (e *SyncTaskExecutor) finishLiteTask(q *liteQueuedTask) {
	q.cancel()
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.liveTasks, q)
	if q.lane != "" && q.active {
		e.busy[q.lane] = false
		e.dispatchLiteLocked(q.lane)
	}
}

type liteTaskInspector struct {
	interfaces.TaskInspector
	executor *SyncTaskExecutor
}

func NewLiteTaskInspector(e *SyncTaskExecutor) interfaces.TaskInspector {
	return &liteTaskInspector{TaskInspector: NewNoopTaskInspector(), executor: e}
}
func (i *liteTaskInspector) cancelMatching(match func(*liteQueuedTask) bool) (int, int, error) {
	e := i.executor
	e.mu.Lock()
	defer e.mu.Unlock()
	pending, active := 0, 0
	for q := range e.liveTasks {
		if match(q) && q.ctx.Err() == nil {
			q.cancel()
			if q.active {
				active++
			} else {
				pending++
			}
		}
	}
	return pending, active, nil
}
func (i *liteTaskInspector) CancelTasksForKnowledge(_ context.Context, id string) (int, int, error) {
	return i.cancelMatching(func(q *liteQueuedTask) bool { return id != "" && q.knowledge == id })
}
func (i *liteTaskInspector) CancelTasksForKnowledgeBase(_ context.Context, kb string, ids, sourceIDs []string) (int, int, error) {
	set := map[string]bool{}
	for _, id := range ids {
		set[id] = true
	}
	return i.cancelMatching(func(q *liteQueuedTask) bool { return (kb != "" && q.kb == kb) || set[q.knowledge] })
}
func (i *liteTaskInspector) QueuedKnowledgeIDs(_ context.Context) (map[string]struct{}, error) {
	e := i.executor
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := map[string]struct{}{}
	for q := range e.liveTasks {
		if q.knowledge != "" && q.ctx.Err() == nil {
			out[q.knowledge] = struct{}{}
		}
	}
	return out, nil
}
func (i *liteTaskInspector) HasQueuedTasksForKnowledge(ctx context.Context, id string) (bool, error) {
	m, err := i.QueuedKnowledgeIDs(ctx)
	_, ok := m[id]
	return ok, err
}
func (i *liteTaskInspector) QueueStats(_ context.Context) ([]types.QueueStat, bool, error) {
	e := i.executor
	e.mu.RLock()
	defer e.mu.RUnlock()
	m := map[string]*types.QueueStat{}
	for q := range e.liveTasks {
		if q.ctx.Err() != nil {
			continue
		}
		lane := q.lane
		if lane == "" {
			lane = "maintenance"
		}
		if m[lane] == nil {
			m[lane] = &types.QueueStat{Name: lane, Pool: "lite", Weight: 1}
		}
		s := m[lane]
		s.Size++
		if q.active {
			s.Active++
		} else {
			s.Pending++
		}
	}
	out := []types.QueueStat{}
	for _, lane := range []string{"documents", "enrichment", "maintenance"} {
		if s := m[lane]; s != nil {
			out = append(out, *s)
		} else {
			out = append(out, types.QueueStat{Name: lane, Pool: "lite", Weight: 1})
		}
	}
	return out, true, nil
}
