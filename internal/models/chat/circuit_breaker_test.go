package chat

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCircuitOpensThenAllowsOneProbeAndRecovers(t *testing.T) {
	state := circuitRegistry{states: map[string]*circuitState{}}
	now := time.Unix(100, 0)
	stale, err := state.begin("A", now)
	require.NoError(t, err)
	for i := 0; i < breakerFailures; i++ {
		finish, err := state.begin("A", now)
		require.NoError(t, err)
		finish(now, circuitFailure)
	}
	stale(now, circuitSuccess)
	_, err = state.begin("A", now)
	require.ErrorIs(t, err, ErrCircuitOpen)
	_, err = state.begin("B", now)
	require.NoError(t, err)
	now = now.Add(breakerCooldown)
	probe, err := state.begin("A", now)
	require.NoError(t, err)
	_, err = state.begin("A", now)
	require.ErrorIs(t, err, ErrCircuitOpen)
	probe(now, circuitFailure)
	_, err = state.begin("A", now)
	require.ErrorIs(t, err, ErrCircuitOpen)
	now = now.Add(breakerCooldown)
	probe, err = state.begin("A", now)
	require.NoError(t, err)
	probe(now, circuitSuccess)
	_, err = state.begin("A", now)
	require.NoError(t, err)
}

func TestCircuitIgnoresCancellationAndInvalidRequests(t *testing.T) {
	ctx := t.Context()
	require.Equal(t, circuitIgnore, circuitOutcome(ctx, &api.HTTPError{StatusCode: http.StatusBadRequest}))
	require.Equal(t, circuitFailure, circuitOutcome(ctx, &api.HTTPError{StatusCode: http.StatusTooManyRequests}))
	require.Equal(t, circuitFailure, circuitOutcome(ctx, &api.HTTPError{StatusCode: http.StatusServiceUnavailable}))
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	require.Equal(t, circuitIgnore, circuitOutcome(ctx, ctx.Err()))
}

type circuitFixtureBase = Chat

type circuitFixture struct {
	circuitFixtureBase
	calls int
}

func (f *circuitFixture) ChatStream(context.Context, []Message, *ChatOptions) (<-chan types.StreamResponse, error) {
	f.calls++
	stream := make(chan types.StreamResponse, 2)
	stream <- types.StreamResponse{ResponseType: types.ResponseTypeError, Content: "failure"}
	stream <- types.StreamResponse{Done: true}
	close(stream)
	return stream, nil
}

func TestCircuitStreamingErrorCannotBeOverwrittenByDone(t *testing.T) {
	fixture := &circuitFixture{}
	client := &circuitChat{backend: fixture, key: "model", circuits: &circuitRegistry{states: map[string]*circuitState{}}}
	for i := 0; i < breakerFailures; i++ {
		stream, err := client.ChatStream(t.Context(), nil, nil)
		require.NoError(t, err)
		frames := 0
		for range stream {
			frames++
		}
		require.Equal(t, 2, frames)
	}
	_, err := client.ChatStream(t.Context(), nil, nil)
	require.ErrorIs(t, err, ErrCircuitOpen)
	require.Equal(t, breakerFailures, fixture.calls)
}

func TestCircuitCountsDeadlineButNotCallerCancellation(t *testing.T) {
	deadline, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	require.Equal(t, circuitFailure, circuitOutcome(deadline, deadline.Err()))
	require.Equal(t, circuitFailure, circuitOutcome(deadline, &api.TransportError{Op: "read", Err: deadline.Err()}))
	cancelled, stop := context.WithCancel(t.Context())
	stop()
	require.Equal(t, circuitIgnore, circuitOutcome(cancelled, cancelled.Err()))
}
