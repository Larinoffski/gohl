// Package metrics owns the Prometheus registry of the service and turns what the
// other packages report into metric values (ADR 0039). The other packages do not
// import Prometheus: internal/ingest offers hooks (ingest.Hooks), internal/httpapi
// offers a per-request record (httpapi.RequestInfo), and this package consumes both.
//
// Labels come from small fixed sets only: the route pattern, the method, the status
// code, an error code, a batch result. Never a tenant, an id or a raw path.
package metrics

import (
	"context"
	"net/http"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"metering/internal/event"
	"metering/internal/httpapi"
	"metering/internal/ingest"
)

// Bucket boundaries, in seconds unless noted. The commit path is milliseconds: a batch
// closes after APP_INGEST_FLUSH_INTERVAL (5 ms by default) and one write to a local
// PostgreSQL takes a few ms, so the resolution is finest between 0.5 ms and 100 ms. The
// tail up to 5 s covers a slow database up to the default APP_STORE_TIMEOUT; anything
// slower lands in +Inf, which is already a failure.
var (
	flushBuckets = []float64{0.0005, 0.001, 0.002, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}
	// An HTTP request adds the flush interval, the body read and the validation.
	httpBuckets = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}
	// A usage read is one index range scan; the same tail as a write.
	usageBuckets = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}
	// Events per batch: 1 (a lone request) to 1000 (the default maximum and the largest request), then up
	// to 10000 for a raised APP_INGEST_BATCH_MAX_EVENTS.
	batchEventsBuckets = []float64{1, 5, 10, 50, 100, 250, 500, 1000, 2500, 5000, 10000}
	// Requests per batch: powers of two up to the default queue size, 256.
	batchRequestsBuckets = []float64{1, 2, 4, 8, 16, 32, 64, 128, 256}
)

// Metrics holds the registry and the collectors. Create it with New.
type Metrics struct {
	// Registry is dedicated to the service: nothing is registered globally.
	Registry *prometheus.Registry

	eventsReceived   prometheus.Counter
	eventsWritten    prometheus.Counter
	eventsDuplicates prometheus.Counter
	batches          *prometheus.CounterVec
	batchEvents      prometheus.Histogram
	batchRequests    prometheus.Histogram
	flushDuration    prometheus.Histogram
	rejected         *prometheus.CounterVec
	httpRequests     *prometheus.CounterVec
	httpDuration     *prometheus.HistogramVec
	usageDuration    prometheus.Histogram
}

// New creates the registry with the Go and process collectors and all service metrics.
func New() *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	f := promauto.With(reg)
	m := &Metrics{
		Registry: reg,
		eventsReceived: f.NewCounter(prometheus.CounterOpts{
			Name: "metering_events_received_total",
			Help: "Events of committed batches, duplicates included."}),
		eventsWritten: f.NewCounter(prometheus.CounterOpts{
			Name: "metering_events_written_total",
			Help: "Events actually inserted into the events table."}),
		eventsDuplicates: f.NewCounter(prometheus.CounterOpts{
			Name: "metering_events_duplicates_total",
			Help: "Events skipped as duplicates of a stored event or of another event of the batch (received minus written)."}),
		batches: f.NewCounterVec(prometheus.CounterOpts{
			Name: "metering_ingest_batches_total",
			Help: "Flushed batches by result: ok or failed."}, []string{"result"}),
		batchEvents: f.NewHistogram(prometheus.HistogramOpts{
			Name: "metering_ingest_batch_events",
			Help: "Events per flushed batch.", Buckets: batchEventsBuckets}),
		batchRequests: f.NewHistogram(prometheus.HistogramOpts{
			Name: "metering_ingest_batch_requests",
			Help: "Requests per flushed batch.", Buckets: batchRequestsBuckets}),
		flushDuration: f.NewHistogram(prometheus.HistogramOpts{
			Name: "metering_ingest_flush_duration_seconds",
			Help: "Duration of the batch write to the store, failed writes included.", Buckets: flushBuckets}),
		rejected: f.NewCounterVec(prometheus.CounterOpts{
			Name: "metering_requests_rejected_total",
			Help: "Requests answered with an error envelope, by the stable error code. Probes are not counted."}, []string{"code"}),
		httpRequests: f.NewCounterVec(prometheus.CounterOpts{
			Name: "metering_http_requests_total",
			Help: "HTTP requests by route pattern, method and status code."}, []string{"route", "method", "code"}),
		httpDuration: f.NewHistogramVec(prometheus.HistogramOpts{
			Name: "metering_http_request_duration_seconds",
			Help: "HTTP request duration by route pattern, method and status code.", Buckets: httpBuckets}, []string{"route", "method", "code"}),
		usageDuration: f.NewHistogram(prometheus.HistogramOpts{
			Name: "metering_usage_read_duration_seconds",
			Help: "Duration of the usage read in the store, failed reads included.", Buckets: usageBuckets}),
	}
	// Every code has a series from the start, so that rate() and absent() behave.
	for _, code := range httpapi.AllErrorCodes {
		m.rejected.WithLabelValues(string(code))
	}
	return m
}

// Handler serves the registry in the Prometheus text format.
func (m *Metrics) Handler() http.Handler {
	return promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{})
}

// IngestHooks returns the hooks that feed the ingest metrics (ingest.NewWithHooks).
//
// Events are counted per committed batch, so received - written is exactly the number
// of duplicates, whatever happens to the clients (a client that timed out may still have
// its events committed). A failed batch counts as a failed batch only.
func (m *Metrics) IngestHooks() ingest.Hooks {
	return ingest.Hooks{OnBatch: func(s ingest.BatchStats) {
		m.batchEvents.Observe(float64(s.Events))
		m.batchRequests.Observe(float64(s.Requests))
		m.flushDuration.Observe(s.Duration.Seconds())
		if s.Failed {
			m.batches.WithLabelValues("failed").Inc()
			return
		}
		m.batches.WithLabelValues("ok").Inc()
		m.eventsReceived.Add(float64(s.Events))
		m.eventsWritten.Add(float64(s.Inserted))
		m.eventsDuplicates.Add(float64(s.Events - s.Inserted))
	}}
}

// ObserveQueue exposes the depth and the capacity of the ingest queue. The depth is read
// when the registry is scraped, not on the request path.
func (m *Metrics) ObserveQueue(depth func() int, capacity int) {
	m.Registry.MustRegister(
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "metering_ingest_queue_depth",
			Help: "Requests waiting in the ingest queue.",
		}, func() float64 { return float64(depth()) }),
		prometheus.NewGaugeFunc(prometheus.GaugeOpts{
			Name: "metering_ingest_queue_capacity",
			Help: "Capacity of the ingest queue, in requests (APP_INGEST_QUEUE_SIZE).",
		}, func() float64 { return float64(capacity) }),
	)
}

// ObserveShuttingDown exposes the shutting-down flag as a 0/1 gauge, read when the
// registry is scraped: the internal server stays up until the end of the shutdown.
func (m *Metrics) ObserveShuttingDown(shuttingDown *atomic.Bool) {
	m.Registry.MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Name: "metering_shutting_down",
		Help: "1 from the shutdown signal to the exit, else 0.",
	}, func() float64 {
		if shuttingDown.Load() {
			return 1
		}
		return 0
	}))
}

// ObserveRequest records a finished HTTP request (httpapi.Observe's callback): the request
// counter and duration by route, method and status, and, for an error envelope on a
// non-probe route, the rejection counter by error code.
func (m *Metrics) ObserveRequest(i httpapi.RequestInfo) {
	status := strconv.Itoa(i.Status)
	method := methodLabel(i.Method)
	m.httpRequests.WithLabelValues(i.Route, method, status).Inc()
	m.httpDuration.WithLabelValues(i.Route, method, status).Observe(i.Duration.Seconds())
	if i.ErrorCode != "" && !i.Probe {
		m.rejected.WithLabelValues(i.ErrorCode).Inc()
	}
}

// methodLabel keeps the method label bounded: a client may send any token as a method.
func methodLabel(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodHead, http.MethodOptions:
		return method
	}
	return "other"
}

// TimeUsage wraps the usage reader so that every read, failed or not, is timed.
func (m *Metrics) TimeUsage(read httpapi.UsageReader) httpapi.UsageReader {
	return func(ctx context.Context, tenant, meter string, from, to time.Time, g event.Granularity) ([]event.Bucket, error) {
		start := time.Now()
		buckets, err := read(ctx, tenant, meter, from, to, g)
		m.usageDuration.Observe(time.Since(start).Seconds())
		return buckets, err
	}
}
