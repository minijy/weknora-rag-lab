package ocr

import (
	"context"
	"github.com/Tencent/WeKnora/internal/models/limiter"
	"github.com/Tencent/WeKnora/internal/types"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestOCRModelProtocolAndCredentials(t *testing.T) {
	allowOCRLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tenant-key" {
			t.Error("stored key missing")
		}
		w.Write([]byte(`{"text":"原文 £5.78"}`))
	}))
	defer srv.Close()
	m := &types.Model{Type: types.ModelTypeOCR, Source: types.ModelSourceRemote, Parameters: types.ModelParameters{Provider: "http", BaseURL: srv.URL, APIKey: "tenant-key"}}
	got, err := RecognizeModel(context.Background(), m, []byte("image"))
	if err != nil || got != "原文 £5.78" {
		t.Fatalf("got %q %v", got, err)
	}
	m.Type = types.ModelTypeKnowledgeQA
	if err := ValidateModel(m); err == nil {
		t.Fatal("accepted chat model as OCR")
	}
	m.Type = types.ModelTypeOCR
	m.Parameters.Provider = "generic"
	if err := ValidateModel(m); err == nil {
		t.Fatal("accepted unsupported OCR protocol")
	}
}

func TestOCRBackgroundCallsHonorSerialModelLimit(t *testing.T) {
	allowOCRLoopback(t)
	limiter.SetGovernor(limiter.NewLocalLimiter(), 4)
	t.Cleanup(func() { limiter.SetGovernor(nil, 0) })
	var active, maxSeen atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		defer active.Add(-1)
		for old := maxSeen.Load(); n > old && !maxSeen.CompareAndSwap(old, n); old = maxSeen.Load() {
		}
		time.Sleep(25 * time.Millisecond)
		w.Write([]byte(`{"text":"OCR"}`))
	}))
	defer server.Close()
	model := &types.Model{ID: "serial-ocr", Name: "CPU OCR", Type: types.ModelTypeOCR, Source: types.ModelSourceRemote, Parameters: types.ModelParameters{Provider: "http", BaseURL: server.URL}}
	var group sync.WaitGroup
	for i := 0; i < 8; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := RecognizeModel(types.WithBackgroundTask(context.Background()), model, []byte("image"))
			if err != nil {
				t.Error(err)
			}
		}()
	}
	group.Wait()
	if maxSeen.Load() != 1 {
		t.Fatalf("default CPU OCR concurrency: %d", maxSeen.Load())
	}
	ctx, cancel := context.WithCancel(types.WithBackgroundTask(context.Background()))
	cancel()
	if _, err := RecognizeModel(ctx, model, []byte("image")); err == nil {
		t.Fatal("canceled OCR was sent")
	}
}
