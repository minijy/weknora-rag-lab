package chat

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/types"
)

// ErrCircuitOpen indicates that no request was sent to the model provider.
var ErrCircuitOpen = errors.New("chat model temporarily unavailable: circuit open")

const breakerFailures = 5
const breakerCooldown = 30 * time.Second

type circuitState struct {
	failures   int
	openUntil  time.Time
	generation uint64
	probe      bool
}

type circuitRegistry struct {
	mu     sync.Mutex
	states map[string]*circuitState
}

var chatCircuits = circuitRegistry{states: make(map[string]*circuitState)}

type circuitChat struct {
	backend  Chat
	key      string
	circuits *circuitRegistry
}

func (r *circuitRegistry) begin(key string, now time.Time) (func(time.Time, int), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.states[key]
	if state == nil {
		if len(r.states) >= 4096 {
			for id, entry := range r.states {
				if !entry.probe && !entry.openUntil.After(now) {
					delete(r.states, id)
					break
				}
			}
		}
		state = &circuitState{}
		if len(r.states) < 4096 {
			r.states[key] = state
		}
	}
	if state.probe || now.Before(state.openUntil) {
		return nil, ErrCircuitOpen
	}
	isProbe := !state.openUntil.IsZero()
	state.probe = isProbe
	generation := state.generation
	return func(finished time.Time, outcome int) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if generation != state.generation {
			return
		}
		if isProbe {
			state.probe = false
		}
		switch outcome {
		case circuitSuccess:
			state.failures = 0
			state.openUntil = time.Time{}
		case circuitFailure:
			state.failures++
			if isProbe || state.failures >= breakerFailures {
				state.openUntil = finished.Add(breakerCooldown)
				state.generation++
			}
		}
	}, nil
}

const (
	circuitIgnore = iota
	circuitSuccess
	circuitFailure
)

func circuitOutcome(ctx context.Context, err error) int {
	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		return circuitIgnore
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return circuitFailure
	}
	if err == nil {
		return circuitSuccess
	}
	var httpError *api.HTTPError
	if errors.As(err, &httpError) {
		if httpError.StatusCode == 429 || httpError.StatusCode >= 500 {
			return circuitFailure
		}
		return circuitIgnore
	}
	var transportError *api.TransportError
	if errors.As(err, &transportError) || errors.Is(err, context.DeadlineExceeded) {
		return circuitFailure
	}
	return circuitIgnore
}

func (c *circuitChat) Chat(ctx context.Context, messages []Message, opts *ChatOptions) (*types.ChatResponse, error) {
	finish, err := c.circuits.begin(c.key, time.Now())
	if err != nil {
		return nil, err
	}
	response, err := c.backend.Chat(ctx, messages, opts)
	if response == nil && err == nil {
		err = &api.TransportError{Op: "read response", Err: errors.New("model returned no response")}
	}
	finish(time.Now(), circuitOutcome(ctx, err))
	return response, err
}

func (c *circuitChat) ChatStream(ctx context.Context, messages []Message, opts *ChatOptions) (<-chan types.StreamResponse, error) {
	finish, err := c.circuits.begin(c.key, time.Now())
	if err != nil {
		return nil, err
	}
	in, err := c.backend.ChatStream(ctx, messages, opts)
	if in == nil && err == nil {
		err = &api.TransportError{Op: "read stream", Err: errors.New("model returned no stream")}
	}
	if err != nil {
		finish(time.Now(), circuitOutcome(ctx, err))
		return in, err
	}
	out := make(chan types.StreamResponse)
	go func() {
		defer close(out)
		outcome := circuitFailure
		streamFailed := false
		defer func() { finish(time.Now(), outcome) }()
		for {
			select {
			case <-ctx.Done():
				outcome = circuitOutcome(ctx, ctx.Err())
				return
			case frame, ok := <-in:
				if !ok {
					if ctx.Err() != nil {
						outcome = circuitOutcome(ctx, ctx.Err())
					}
					return
				}
				if frame.ResponseType == types.ResponseTypeError {
					outcome = circuitFailure
					streamFailed = true
				} else if frame.Done && !streamFailed {
					outcome = circuitSuccess
				}
				select {
				case out <- frame:
				case <-ctx.Done():
					outcome = circuitOutcome(ctx, ctx.Err())
					return
				}
			}
		}
	}()
	return out, nil
}

func (c *circuitChat) GetModelID() string   { return c.backend.GetModelID() }
func (c *circuitChat) GetModelName() string { return c.backend.GetModelName() }
