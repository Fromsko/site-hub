// Package observability provides zero-intrusion logging, metrics collection, and
// interface decorators for SiteHub.
//
// Design Rationale (Why):
// Passing logger/metrics objects into every business method pollutes domain signatures.
// Instead, trace_id is propagated via context.Context, HTTP requests are instrumented in
// middleware, and RuntimeDriver is wrapped with an InstrumentedDriver decorator so
// latency and error counters are recorded transparently.
//
// Invariants:
//   - All metric updates are goroutine-safe via atomic counters and mutex-guarded maps.
//   - TraceIDFromContext always returns a non-empty string for log correlation.
package observability

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"html-manager/internal/domain"
)

type ctxKey string

const traceIDKey ctxKey = "trace_id"

func NewLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
}

func WithTraceID(ctx context.Context, id string) context.Context {
	if id == "" {
		id = GenerateTraceID()
	}
	return context.WithValue(ctx, traceIDKey, id)
}

func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return "none"
	}
	if v, ok := ctx.Value(traceIDKey).(string); ok && v != "" {
		return v
	}
	return "none"
}

func GenerateTraceID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Metrics stores lightweight in-process counters and latency totals exported at /metrics.
type Metrics struct {
	mu           sync.RWMutex
	httpRequests map[string]*atomic.Int64
	deployTotal  map[string]*atomic.Int64
	driverOps    map[string]*atomic.Int64
	driverErrs   map[string]*atomic.Int64
}

func NewMetrics() *Metrics {
	return &Metrics{
		httpRequests: make(map[string]*atomic.Int64),
		deployTotal:  make(map[string]*atomic.Int64),
		driverOps:    make(map[string]*atomic.Int64),
		driverErrs:   make(map[string]*atomic.Int64),
	}
}

func (m *Metrics) inc(bucket map[string]*atomic.Int64, key string) {
	m.mu.RLock()
	c, ok := bucket[key]
	m.mu.RUnlock()
	if !ok {
		m.mu.Lock()
		c, ok = bucket[key]
		if !ok {
			c = &atomic.Int64{}
			bucket[key] = c
		}
		m.mu.Unlock()
	}
	c.Add(1)
}

func (m *Metrics) RecordHTTP(method string, status int) {
	m.inc(m.httpRequests, fmt.Sprintf("%s_%d", method, status))
}

func (m *Metrics) RecordDeploy(siteType, status string) {
	m.inc(m.deployTotal, fmt.Sprintf("%s_%s", siteType, status))
}

func (m *Metrics) RecordDriverOp(op string, err error) {
	m.inc(m.driverOps, op)
	if err != nil {
		m.inc(m.driverErrs, op)
	}
}

func (m *Metrics) PrometheusText() string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var sb strings.Builder
	writeMap := func(name string, data map[string]*atomic.Int64) {
		keys := make([]string, 0, len(data))
		for k := range data {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&sb, "%s{label=%q} %d\n", name, k, data[k].Load())
		}
	}
	writeMap("sitehub_http_requests_total", m.httpRequests)
	writeMap("sitehub_deployments_total", m.deployTotal)
	writeMap("sitehub_driver_ops_total", m.driverOps)
	writeMap("sitehub_driver_errors_total", m.driverErrs)
	return sb.String()
}

// InstrumentedDriver wraps any RuntimeDriver to record operation counts, errors, and
// structured duration logs without modifying driver implementations.
type InstrumentedDriver struct {
	next    domain.RuntimeDriver
	logger  *slog.Logger
	metrics *Metrics
}

func WrapDriver(next domain.RuntimeDriver, logger *slog.Logger, metrics *Metrics) domain.RuntimeDriver {
	return &InstrumentedDriver{next: next, logger: logger, metrics: metrics}
}

func (d *InstrumentedDriver) Enabled() bool { return d.next.Enabled() }
func (d *InstrumentedDriver) Name() string    { return d.next.Name() }

func (d *InstrumentedDriver) Deploy(ctx context.Context, site domain.Site, dep domain.Deployment) error {
	start := time.Now()
	err := d.next.Deploy(ctx, site, dep)
	d.metrics.RecordDriverOp("deploy", err)
	d.logger.Info("driver.deploy",
		"trace_id", TraceIDFromContext(ctx),
		"driver", d.next.Name(),
		"site", site.Slug,
		"duration_ms", time.Since(start).Milliseconds(),
		"error", err,
	)
	return err
}

func (d *InstrumentedDriver) Rollback(ctx context.Context, site domain.Site, target domain.Deployment) error {
	start := time.Now()
	err := d.next.Rollback(ctx, site, target)
	d.metrics.RecordDriverOp("rollback", err)
	d.logger.Info("driver.rollback",
		"trace_id", TraceIDFromContext(ctx),
		"driver", d.next.Name(),
		"site", site.Slug,
		"duration_ms", time.Since(start).Milliseconds(),
		"error", err,
	)
	return err
}

func (d *InstrumentedDriver) Status(ctx context.Context, site domain.Site) (domain.RuntimeStatus, error) {
	st, err := d.next.Status(ctx, site)
	d.metrics.RecordDriverOp("status", err)
	return st, err
}

func (d *InstrumentedDriver) Logs(ctx context.Context, site domain.Site, tail int) (io.ReadCloser, error) {
	rc, err := d.next.Logs(ctx, site, tail)
	d.metrics.RecordDriverOp("logs", err)
	return rc, err
}
