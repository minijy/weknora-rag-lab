package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Opt-in: real provider success is required both before and after the fault.
// Fault injection is local; it never sends intentional failures to the provider.
func TestCircuitRealProviderFaultRecovery(t *testing.T) {
	keyPath := os.Getenv("WEKNORA_CIRCUIT_ACCEPTANCE_KEY_FILE")
	if keyPath == "" {
		t.Skip("real-model acceptance is opt-in")
	}
	key, err := os.ReadFile(keyPath)
	require.NoError(t, err)
	baseURL := os.Getenv("WEKNORA_CIRCUIT_ACCEPTANCE_BASE_URL")
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com/v1beta/openai"
	}
	base, err := url.Parse(baseURL)
	require.NoError(t, err)
	require.Equal(t, "https", base.Scheme)
	require.Contains(t, []string{"generativelanguage.googleapis.com", "api.groq.com"}, base.Hostname())
	t.Setenv("SSRF_WHITELIST_EXTRA", "127.0.0.1,"+base.Hostname())
	upstream := &url.URL{Scheme: base.Scheme, Host: base.Host}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var failing atomic.Bool
	var calls atomic.Int32
	var delay atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if failing.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"message":"isolated injected outage"}}`))
			return
		}
		if delay.Load() {
			time.Sleep(300 * time.Millisecond)
		}
		r.Host = upstream.Host
		proxy.ServeHTTP(w, r)
	}))
	defer server.Close()
	modelName := os.Getenv("WEKNORA_CIRCUIT_ACCEPTANCE_MODEL")
	if modelName == "" {
		modelName = "gemini-3-flash-preview"
	}
	provider := os.Getenv("WEKNORA_CIRCUIT_ACCEPTANCE_PROVIDER")
	if provider == "" {
		provider = "gemini"
	}
	config := ChatConfig{Source: types.ModelSourceRemote, Provider: provider, ModelName: modelName, ModelID: "acceptance-fault-recovery", BaseURL: server.URL + strings.TrimSuffix(base.Path, "/"), APIKey: strings.TrimSpace(string(key))}
	model, err := NewChat(&config, nil)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	messages := []Message{{Role: "system", Content: "Answer only from the supplied evidence, in one sentence."}, {Role: "user", Content: "Evidence from SQLite WAL documentation: By default, SQLite does a checkpoint automatically when the WAL file reaches a threshold size of 1000 pages. Question: What is the default automatic checkpoint threshold?"}}
	options := &ChatOptions{MaxCompletionTokens: 1024}
	first, err := model.Chat(ctx, messages, options)
	require.NoError(t, err)
	require.Contains(t, first.Content, "1000")
	failing.Store(true)
	for range breakerFailures {
		_, err = model.Chat(ctx, messages, options)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrCircuitOpen)
	}
	before := calls.Load()
	_, err = model.Chat(ctx, messages, options)
	require.ErrorIs(t, err, ErrCircuitOpen)
	require.Equal(t, before, calls.Load())
	failing.Store(false)
	config.ModelID = "acceptance-unaffected-model"
	other, err := NewChat(&config, nil)
	require.NoError(t, err)
	independent, err := other.Chat(ctx, messages, options)
	require.NoError(t, err)
	require.Contains(t, independent.Content, "1000")
	time.Sleep(breakerCooldown + 100*time.Millisecond)
	delay.Store(true)
	done := make(chan error, 1)
	var recovered string
	before = calls.Load()
	go func() {
		answer, err := model.Chat(ctx, messages, options)
		if answer != nil {
			recovered = answer.Content
		}
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for calls.Load() == before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_, err = model.Chat(ctx, messages, options)
	require.ErrorIs(t, err, ErrCircuitOpen)
	require.NoError(t, <-done)
	require.Contains(t, recovered, "1000")
	final, err := model.Chat(ctx, messages, options)
	require.NoError(t, err)
	require.Contains(t, final.Content, "1000")
	if path := os.Getenv("WEKNORA_CIRCUIT_ACCEPTANCE_EVIDENCE"); path != "" {
		data, _ := json.MarshalIndent(map[string]interface{}{"model": config.ModelName, "real_before": first.Content, "other_model_during_open": independent.Content, "recovery": recovered, "real_after": final.Content, "threshold": breakerFailures, "cooldown_seconds": breakerCooldown.Seconds(), "sixth_call_reached_backend": false, "half_open_single_probe": true, "passed": true}, "", "  ")
		require.NoError(t, os.WriteFile(path, data, 0600))
	}
}
