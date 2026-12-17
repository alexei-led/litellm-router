package server

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
)

func routeBuckets() [10]float64 {
	return [...]float64{.001, .002, .005, .01, .025, .05, .1, .2, .4, .8}
}

type requestLabel struct {
	endpoint string
	status   int
}

type metrics struct {
	mu                  sync.Mutex
	requests            map[requestLabel]uint64
	replays, unexpected uint64
	buckets             [10]uint64
	count               uint64
	sum                 float64
}

func (m *metrics) observeLatency(seconds float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, bound := range routeBuckets() {
		if seconds <= bound {
			m.buckets[i]++
		}
	}
	m.count++
	m.sum += seconds
}

func (m *metrics) write(w io.Writer, flow map[string]uint64) {
	m.mu.Lock()
	requests := maps.Clone(m.requests)
	replays, unexpected := m.replays, m.unexpected
	buckets, count, sum := m.buckets, m.count, m.sum
	m.mu.Unlock()

	_, _ = fmt.Fprintln(w, "# TYPE router_http_requests_total counter") // The response is already being sent; there is no error response to send.
	for label, n := range requests {
		_, _ = fmt.Fprintf(w, "router_http_requests_total{endpoint=%q,status=%q} %d\n", label.endpoint, fmt.Sprint(label.status), n) // The response is already being sent; there is no error response to send.
	}
	_, _ = fmt.Fprintf(w, "# TYPE router_http_replay_rejections_total counter\nrouter_http_replay_rejections_total %d\n", replays)              // The response is already being sent; there is no error response to send.
	_, _ = fmt.Fprintf(w, "# TYPE router_http_unexpected_flow_errors_total counter\nrouter_http_unexpected_flow_errors_total %d\n", unexpected) // The response is already being sent; there is no error response to send.
	const name = "router_http_route_duration_seconds"
	_, _ = fmt.Fprintf(w, "# TYPE %s histogram\n", name) // The response is already being sent; there is no error response to send.
	for i, bound := range routeBuckets() {
		_, _ = fmt.Fprintf(w, "%s_bucket{le=\"%g\"} %d\n", name, bound, buckets[i]) // The response is already being sent; there is no error response to send.
	}
	_, _ = fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n%s_sum %g\n%s_count %d\n", name, count, name, sum, name, count) // The response is already being sent; there is no error response to send.
	writeCounters(w, "router_", flow)
}

func writeCounters(w io.Writer, prefix string, counters map[string]uint64) {
	for _, key := range slices.Sorted(maps.Keys(counters)) {
		writeCounter(w, prefix+key+"_total", counters[key])
	}
}

func writeCounter(w io.Writer, name string, value uint64) {
	_, _ = fmt.Fprintf(w, "# TYPE %s counter\n%s %d\n", name, name, value) // The response is already being sent; there is no error response to send.
}
