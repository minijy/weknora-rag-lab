package monitoring

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
)

// PhaseType represents different phases of the RAG pipeline
type PhaseType string

const (
	PhaseQueryParsing      PhaseType = "query_parsing"
	PhaseRetrieval         PhaseType = "retrieval"
	PhaseRerank            PhaseType = "rerank"
	PhaseEmbedding         PhaseType = "embedding"
	PhaseGeneration        PhaseType = "generation"
	PhaseTotal             PhaseType = "total"
	PhaseSemanticCache     PhaseType = "semantic_cache"
	PhaseGuardrails        PhaseType = "guardrails"
)

// MonitorEvent represents a monitoring event
type MonitorEvent struct {
	Phase      PhaseType    `json:"phase"`
	StartTime  time.Time    `json:"start_time"`
	EndTime    time.Time    `json:"end_time"`
	Duration   time.Duration `json:"duration"`
	Error      error        `json:"error,omitempty"`
	Metadata   map[string]interface{} `json:"metadata,omitempty"`
}

// Metrics stores latency percentiles for different phases
type Metrics struct {
	PhaseLatencies map[PhaseType]*LatencyMetrics
	TotalEvents    int
	Errors         int
}

// LatencyMetrics stores latency percentiles for a single phase
type LatencyMetrics struct {
	Count    int
	P50      time.Duration
	P95      time.Duration
	P99      time.Duration
	Min      time.Duration
	Max      time.Duration
	Average  time.Duration
	Samples  []time.Duration
}

// Monitoring provides comprehensive monitoring for the RAG pipeline
type Monitoring struct {
	mu             sync.RWMutex
	events         []MonitorEvent
	phaseSamples   map[PhaseType][]time.Duration
	startTime      time.Time
	totalErrors    int
	maxSamples     int
}

// Config configures the monitoring system
type Config struct {
	MaxSamples int // Maximum number of samples to keep per phase
}

// New creates a new Monitoring instance
func New(config Config) *Monitoring {
	if config.MaxSamples == 0 {
		config.MaxSamples = 10000
	}

	return &Monitoring{
		phaseSamples: make(map[PhaseType][]time.Duration),
		maxSamples:   config.MaxSamples,
		startTime:    time.Now(),
	}
}

// StartPhase starts timing a new phase
func (m *Monitoring) StartPhase(ctx context.Context, phase PhaseType) *MonitorEvent {
	return &MonitorEvent{
		Phase:     phase,
		StartTime: time.Now(),
		Metadata:  make(map[string]interface{}),
	}
}

// EndPhase ends timing a phase and records the metrics
func (m *Monitoring) EndPhase(event *MonitorEvent) {
	event.EndTime = time.Now()
	event.Duration = event.EndTime.Sub(event.StartTime)

	m.mu.Lock()
	defer m.mu.Unlock()

	m.events = append(m.events, *event)
	m.phaseSamples[event.Phase] = append(m.phaseSamples[event.Phase], event.Duration)

	// Maintain max samples limit
	m.trimSamples(event.Phase)

	// Track errors
	if event.Error != nil {
		m.totalErrors++
	}
}

// RecordError records an error event
func (m *Monitoring) RecordError(phase PhaseType, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.totalErrors++
	m.events = append(m.events, MonitorEvent{
		Phase:      phase,
		StartTime:  time.Now(),
		EndTime:    time.Now(),
		Duration:   0,
		Error:      err,
		Metadata:   map[string]interface{}{"error": err.Error()},
	})
}

// RecordMetric records a custom metric with metadata
func (m *Monitoring) RecordMetric(phase PhaseType, duration time.Duration, metadata map[string]interface{}, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	event := MonitorEvent{
		Phase:     phase,
		StartTime: time.Now(),
		EndTime:   time.Now().Add(duration),
		Duration:  duration,
		Metadata:  metadata,
	}

	if err != nil {
		event.Error = err
		m.totalErrors++
	}

	m.events = append(m.events, event)
	m.phaseSamples[phase] = append(m.phaseSamples[phase], duration)
	m.trimSamples(phase)
}

// GetMetrics returns the current metrics
func (m *Monitoring) GetMetrics() Metrics {
	m.mu.RLock()
	defer m.mu.RUnlock()

	metrics := Metrics{
		PhaseLatencies: make(map[PhaseType]*LatencyMetrics),
		TotalEvents:    len(m.events),
		Errors:         m.totalErrors,
	}

	for phase, samples := range m.phaseSamples {
		metrics.PhaseLatencies[phase] = calculateLatencyMetrics(samples)
	}

	return metrics
}

// GetPhaseLatency returns latency metrics for a specific phase
func (m *Monitoring) GetPhaseLatency(phase PhaseType) *LatencyMetrics {
	m.mu.RLock()
	defer m.mu.RUnlock()

	samples, exists := m.phaseSamples[phase]
	if !exists || len(samples) == 0 {
		return nil
	}

	return calculateLatencyMetrics(samples)
}

// calculateLatencyMetrics calculates percentiles and statistics from samples
func calculateLatencyMetrics(samples []time.Duration) *LatencyMetrics {
	if len(samples) == 0 {
		return &LatencyMetrics{}
	}

	// Sort samples for percentile calculation
	sorted := make([]time.Duration, len(samples))
	copy(sorted, samples)
	sortDurations(sorted)

	total := time.Duration(0)
	var min, max time.Duration

	for i, d := range sorted {
		total += d
		if i == 0 || d < min {
			min = d
		}
		if i == 0 || d > max {
			max = d
		}
	}

	count := len(sorted)
	return &LatencyMetrics{
		Count:     count,
		P50:       getPercentile(sorted, 50),
		P95:       getPercentile(sorted, 95),
		P99:       getPercentile(sorted, 99),
		Min:       min,
		Max:       max,
		Average:   total / time.Duration(count),
		Samples:   sorted,
	}
}

// getPercentile calculates the p-th percentile from sorted samples
func getPercentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}

	index := int(float64(len(sorted)-1) * p / 100)
	if index >= len(sorted) {
		index = len(sorted) - 1
	}
	return sorted[index]
}

// sortDurations sorts durations in place
func sortDurations(durations []time.Duration) {
	for i := 0; i < len(durations)-1; i++ {
		for j := i + 1; j < len(durations); j++ {
			if durations[j] < durations[i] {
				durations[i], durations[j] = durations[j], durations[i]
			}
		}
	}
}

// trimSamples keeps only the most recent samples up to maxSamples
func (m *Monitoring) trimSamples(phase PhaseType) {
	samples := m.phaseSamples[phase]
	if len(samples) > m.maxSamples {
		m.phaseSamples[phase] = samples[len(samples)-m.maxSamples:]
	}
}

// ExportEvents exports all events for analysis
func (m *Monitoring) ExportEvents() []MonitorEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()

	events := make([]MonitorEvent, len(m.events))
	copy(events, m.events)
	return events
}

// ExportPhaseEvents exports events for a specific phase
func (m *Monitoring) ExportPhaseEvents(phase PhaseType) []MonitorEvent {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var phaseEvents []MonitorEvent
	for _, e := range m.events {
		if e.Phase == phase {
			phaseEvents = append(phaseEvents, e)
		}
	}
	return phaseEvents
}

// Reset clears all recorded data
func (m *Monitoring) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.events = nil
	m.phaseSamples = make(map[PhaseType][]time.Duration)
	m.totalErrors = 0
	m.startTime = time.Now()
}

// String returns a human-readable summary of the metrics
func (m *Monitoring) String() string {
	metrics := m.GetMetrics()

	var sb strings.Builder
	sb.WriteString("=== Monitoring Summary ===\n")
	sb.WriteString(fmt.Sprintf("Total Events: %d\n", metrics.TotalEvents))
	sb.WriteString(fmt.Sprintf("Total Errors: %d\n", metrics.Errors))
	sb.WriteString(fmt.Sprintf("Uptime: %v\n\n", time.Since(m.startTime)))

	for phase, lat := range metrics.PhaseLatencies {
		sb.WriteString(fmt.Sprintf("%s:\n", phase))
		sb.WriteString(fmt.Sprintf("  Count: %d\n", lat.Count))
		sb.WriteString(fmt.Sprintf("  P50: %v\n", lat.P50))
		sb.WriteString(fmt.Sprintf("  P95: %v\n", lat.P95))
		sb.WriteString(fmt.Sprintf("  P99: %v\n", lat.P99))
		sb.WriteString(fmt.Sprintf("  Min: %v\n", lat.Min))
		sb.WriteString(fmt.Sprintf("  Max: %v\n", lat.Max))
		sb.WriteString(fmt.Sprintf("  Avg: %v\n", lat.Average))
		sb.WriteString("\n")
	}

	return sb.String()
}

// LogMetrics logs the current metrics using the logger
func (m *Monitoring) LogMetrics(ctx context.Context) {
	metrics := m.GetMetrics()
	logger.Infof(ctx, "monitoring: %s", metrics.String())
}

// String returns a string representation of Metrics for logging
func (m Metrics) String() string {
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Metrics(total_events=%d, errors=%d, phases=%d):", m.TotalEvents, m.Errors, len(m.PhaseLatencies)))
	for phase, lat := range m.PhaseLatencies {
		sb.WriteString(fmt.Sprintf("\n  %s: count=%d, p50=%v, p95=%v, p99=%v", phase, lat.Count, lat.P50, lat.P95, lat.P99))
	}
	return sb.String()
}
