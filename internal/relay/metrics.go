package relay

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// metrics is the relay's Prometheus exposition. It renders the text format
// directly: the relay serves a small fixed set of series with enum labels
// only, and a dependency would be heavier than the format.
//
// No relay ID or grant ID is ever a label: cardinality belongs in debug logs,
// not in metrics.
type metrics struct {
	gauges func() (servers, tunnels, streams, pending int)
	mu     sync.Mutex

	streamsOpened  int
	streamsClosed  map[string]int
	bytes          map[string]int
	connectResults map[string]int
	authFailures   map[string]int

	connectLatency histogram
}

// histogram is a fixed-bucket cumulative Prometheus histogram.
type histogram struct {
	bounds   []float64
	buckets  []int
	overflow int
	sum      float64
	count    int
}

var histogramBounds = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// newMetrics builds the exposition. gauges reports the live gauge values at
// scrape time.
func newMetrics(gauges func() (servers, tunnels, streams, pending int)) *metrics {
	return &metrics{
		gauges:         gauges,
		streamsClosed:  make(map[string]int),
		bytes:          make(map[string]int),
		connectResults: make(map[string]int),
		authFailures:   make(map[string]int),
		connectLatency: histogram{bounds: histogramBounds, buckets: make([]int, len(histogramBounds))},
	}
}

// observeConnect records one connect attempt's outcome and duration.
func (m *metrics) observeConnect(result string, seconds float64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.connectResults[result]++
	m.connectLatency.observe(seconds)
}

// observeAuthFailure records one refused connect by reason.
func (m *metrics) observeAuthFailure(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.authFailures[reason]++
}

// observeStreamOpen records one opened stream.
func (m *metrics) observeStreamOpen() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamsOpened++
}

// observeStreamClose records one closed stream by reason.
func (m *metrics) observeStreamClose(reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.streamsClosed[reason]++
}

// observeBytes records copied bytes by direction.
func (m *metrics) observeBytes(direction string, n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bytes[direction] += n
}

// snapshot renders the exposition under the lock.
func (m *metrics) snapshot() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	gauge := func(name, help string, value int) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n%s %s\n", name, help, name, name, strconv.Itoa(value))
	}
	servers, tunnels, streams, pending := m.gauges()
	gauge("relay_connected_servers", "Servers with a live control connection.", servers)
	gauge("relay_data_tunnels_up", "Servers with a live data tunnel.", tunnels)
	gauge("relay_active_streams", "Streams currently carried.", streams)
	gauge("relay_pending_connects", "Connects currently being established.", pending)

	fmt.Fprintf(&b, "# HELP relay_streams_opened_total Streams opened.\n# TYPE relay_streams_opened_total counter\nrelay_streams_opened_total %s\n", strconv.Itoa(m.streamsOpened))
	writeCounterMap(&b, "relay_streams_closed_total", "Streams closed, by reason.", m.streamsClosed)
	writeCounterMap(&b, "relay_bytes_total", "Bytes copied, by direction.", m.bytes)
	writeCounterMap(&b, "relay_connect_results_total", "Connect attempts, by result.", m.connectResults)
	writeCounterMap(&b, "relay_auth_failures_total", "Refused connect credentials, by reason.", m.authFailures)

	fmt.Fprintf(&b, "# HELP relay_connect_duration_seconds Connect establishment duration.\n# TYPE relay_connect_duration_seconds histogram\n")
	cumulative := 0
	for i, bound := range m.connectLatency.bounds {
		cumulative += m.connectLatency.buckets[i]
		fmt.Fprintf(&b, "relay_connect_duration_seconds_bucket{le=\"%s\"} %s\n", formatFloat(bound), strconv.Itoa(cumulative))
	}
	cumulative += m.connectLatency.overflow
	fmt.Fprintf(&b, "relay_connect_duration_seconds_bucket{le=\"+Inf\"} %s\n", strconv.Itoa(cumulative))
	fmt.Fprintf(&b, "relay_connect_duration_seconds_sum %s\n", formatFloat(m.connectLatency.sum))
	fmt.Fprintf(&b, "relay_connect_duration_seconds_count %s\n", strconv.Itoa(m.connectLatency.count))
	return b.String()
}

func (m *metrics) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write([]byte(m.snapshot()))
	})
}

func writeCounterMap(b *strings.Builder, name, help string, values map[string]int) {
	fmt.Fprintf(b, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(b, "%s{%s=%q} %s\n", name, labelKey(name), key, strconv.Itoa(values[key]))
	}
}

// labelKey derives the label name from the metric name: the trailing _total
// is not part of the label.
func labelKey(metric string) string {
	metric = strings.TrimSuffix(metric, "_total")
	switch metric {
	case "relay_streams_closed":
		return "reason"
	case "relay_bytes":
		return "direction"
	case "relay_connect_results":
		return "result"
	case "relay_auth_failures":
		return "reason"
	}
	return "reason"
}

func (h *histogram) observe(seconds float64) {
	for i, bound := range h.bounds {
		if seconds <= bound {
			h.buckets[i]++
			break
		}
		if i == len(h.bounds)-1 {
			h.overflow++
		}
	}
	h.sum += seconds
	h.count++
}

func formatFloat(value float64) string {
	return strconv.FormatFloat(value, 'g', -1, 64)
}
