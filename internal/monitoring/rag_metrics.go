package monitoring

import (
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var (
	ragRegistry = prometheus.NewRegistry()
	ragRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "weknora_rag_requests_total",
		Help: "Ordinary knowledge QA turns with a terminal answer or error event.",
	}, []string{"status"})
	ragAnswerTokens = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "weknora_rag_answer_tokens_total",
		Help: "Provider-reported input and output tokens for completed ordinary QA answers.",
	})
	ragQueryDuration = prometheus.NewHistogram(prometheus.HistogramOpts{
		Name:    "weknora_rag_query_duration_seconds",
		Help:    "Time from an accepted ordinary knowledge QA turn to its final answer event.",
		Buckets: []float64{0.025, 0.05, 0.1, 0.2, 0.3, 0.5, 0.75, 1, 1.5, 2, 3, 5, 10, 20, 60},
	})
	ragLatency = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "weknora_rag_stage_duration_seconds",
		Help:    "Duration of WeKnora RAG pipeline stages.",
		Buckets: []float64{0.01, 0.025, 0.05, 0.1, 0.2, 0.3, 0.5, 0.75, 1, 1.5, 2, 3, 5, 10, 20, 60},
	}, []string{"stage", "status"})
)

func init() {
	ragRegistry.MustRegister(ragLatency, ragQueryDuration, ragRequests, ragAnswerTokens)
	ragRequests.WithLabelValues("ok")
	ragRequests.WithLabelValues("error")
}

// RecordRAGStage records durations without query content or tenant identifiers.
func RecordRAGStage(stage, status string, elapsed time.Duration) {
	ragLatency.WithLabelValues(stage, status).Observe(elapsed.Seconds())
}

// RecordRAGQueryCompletion observes a terminal answer, including a fixed fallback.
func RecordRAGQueryCompletion(elapsed time.Duration, tokens int) {
	ragRequests.WithLabelValues("ok").Inc()
	ragQueryDuration.Observe(elapsed.Seconds())
	ragAnswerTokens.Add(float64(max(tokens, 0)))
}

func RecordRAGQueryFailure() {
	ragRequests.WithLabelValues("error").Inc()
}

func RAGMetricsHandler() http.Handler {
	return promhttp.HandlerFor(ragRegistry, promhttp.HandlerOpts{})
}
