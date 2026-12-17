// Package telemetry holds the plugin's own metrics, its HTTP endpoint and rate-limited logging.
package telemetry

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

const ns = "docker_otlp"

// Registry holds every metric of the plugin.
var Registry = prometheus.NewRegistry()

var (
	LinesReceived = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "lines_received_total",
		Help: "Log lines read from containers, after partial messages are joined.",
	}, []string{"container"})
	BytesReceived = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "bytes_received_total",
		Help: "Bytes of log lines read from containers.",
	}, []string{"container"})
	RecordsExported = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "records_exported_total",
		Help: "Log records accepted by the endpoint.",
	}, []string{"container"})
	RecordsDropped = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "records_dropped_total",
		Help: "Log records dropped, by reason: queue_full, export_failed, rejected, shutdown.",
	}, []string{"container", "reason"})
	ExportRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "export_requests_total",
		Help: "Export requests, by result: success, retryable_error, permanent_error.",
	}, []string{"container", "result"})
	ExportRetries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "export_retries_total",
		Help: "Export retries.",
	}, []string{"container"})
	QueueBytes = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: ns, Name: "queue_bytes",
		Help: "Estimated bytes of records waiting in the queue.",
	}, []string{"container"})
	QueueRecords = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: ns, Name: "queue_records",
		Help: "Records waiting in the queue.",
	}, []string{"container"})
	ParseErrors = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "parse_errors_total",
		Help: "Lines that looked like JSON but failed to parse.",
	}, []string{"container"})
	MultilineFlushes = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "multiline_flushes_total",
		Help: "Multiline records flushed, by reason: next, timeout, max_lines, max_size, json, close.",
	}, []string{"container", "reason"})
	LinesTruncated = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: ns, Name: "lines_truncated_total",
		Help: "Lines cut at otlp-max-line-size.",
	}, []string{"container"})
	ContainersActive = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: ns, Name: "containers_active",
		Help: "Containers currently logging through the plugin.",
	})
	BatchRecords = prometheus.NewHistogram(prometheus.HistogramOpts{
		Namespace: ns, Name: "batch_records",
		Help:    "Records per export request.",
		Buckets: []float64{1, 5, 10, 50, 100, 250, 500, 1000, 2500, 5000},
	})
	ExportDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: ns, Name: "export_duration_seconds",
		Help:    "Duration of one export request.",
		Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
	}, []string{"protocol"})
)

// perContainer lists the vectors that carry a container label, so they can be cleaned up.
var perContainer = []interface {
	DeletePartialMatch(prometheus.Labels) int
}{
	LinesReceived, BytesReceived, RecordsExported, RecordsDropped, ExportRequests, ExportRetries,
	QueueBytes, QueueRecords, ParseErrors, MultilineFlushes, LinesTruncated,
}

func init() {
	Registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		LinesReceived, BytesReceived, RecordsExported, RecordsDropped, ExportRequests, ExportRetries,
		QueueBytes, QueueRecords, ParseErrors, MultilineFlushes, LinesTruncated,
		ContainersActive, BatchRecords, ExportDuration,
	)
}

// Forget removes every series of a container, so stopped containers do not pile up.
func Forget(container string) {
	for _, v := range perContainer {
		v.DeletePartialMatch(prometheus.Labels{"container": container})
	}
}
