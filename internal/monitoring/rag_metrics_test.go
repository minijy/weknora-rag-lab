package monitoring

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRAGQueryDurationExportsAdapterInputs(t *testing.T) {
	RecordRAGQueryCompletion(300*time.Millisecond, 123)
	RecordRAGQueryFailure()
	recorder := httptest.NewRecorder()
	RAGMetricsHandler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Contains(t, recorder.Body.String(), "weknora_rag_query_duration_seconds_count 1")
	require.Contains(t, recorder.Body.String(), "weknora_rag_query_duration_seconds_sum 0.3")
	require.Contains(t, recorder.Body.String(), `weknora_rag_requests_total{status="ok"} 1`)
	require.Contains(t, recorder.Body.String(), `weknora_rag_requests_total{status="error"} 1`)
	require.Contains(t, recorder.Body.String(), "weknora_rag_answer_tokens_total 123")
}
