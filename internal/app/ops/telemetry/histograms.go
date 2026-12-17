package telemetry

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

var metricDurationBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60,
}

type durationHistogram struct {
	buckets []float64
	counts  []uint64
	sum     float64
	count   uint64
}

func newDurationHistogram() *durationHistogram {
	return &durationHistogram{
		buckets: append([]float64(nil), metricDurationBuckets...),
		counts:  make([]uint64, len(metricDurationBuckets)),
	}
}

func (h *durationHistogram) observe(seconds float64) {
	if seconds < 0 {
		seconds = 0
	}
	h.sum += seconds
	h.count++
	for index, upper := range h.buckets {
		if seconds <= upper {
			h.counts[index]++
		}
	}
}

type histogramKey struct {
	first  string
	second string
}

type mismatchKey struct {
	tool     string
	primary  string
	baseline string
}

type Histograms struct {
	mu                   sync.Mutex
	turns                map[histogramKey]*durationHistogram
	provider             map[histogramKey]*durationHistogram
	tools                map[histogramKey]*durationHistogram
	queues               map[histogramKey]*durationHistogram
	cron                 map[histogramKey]*durationHistogram
	policyApprovalWait   map[histogramKey]*durationHistogram
	policyDecisions      map[histogramKey]uint64
	policyHashMismatches map[string]uint64
	policyMismatches     map[mismatchKey]uint64
}

func NewHistograms() *Histograms {
	return &Histograms{
		turns:                make(map[histogramKey]*durationHistogram),
		provider:             make(map[histogramKey]*durationHistogram),
		tools:                make(map[histogramKey]*durationHistogram),
		queues:               make(map[histogramKey]*durationHistogram),
		cron:                 make(map[histogramKey]*durationHistogram),
		policyApprovalWait:   make(map[histogramKey]*durationHistogram),
		policyDecisions:      make(map[histogramKey]uint64),
		policyHashMismatches: make(map[string]uint64),
		policyMismatches:     make(map[mismatchKey]uint64),
	}
}

// ObserveTurn records one terminal turn duration.
func (m *Histograms) ObserveTurn(source, status string, duration time.Duration) {
	if m == nil {
		return
	}
	m.observe(m.turns, source, status, duration)
}

// ObserveProvider records one provider request duration.
func (m *Histograms) ObserveProvider(providerName, status string, duration time.Duration) {
	if m == nil {
		return
	}
	m.observe(m.provider, providerName, status, duration)
}

// ObserveTool records one tool execution duration.
func (m *Histograms) ObserveTool(toolName, status string, duration time.Duration) {
	if m == nil {
		return
	}
	m.observe(m.tools, toolName, status, duration)
}

// ObserveQueueWait records enqueue-to-claim latency for one source.
func (m *Histograms) ObserveQueueWait(source string, duration time.Duration) {
	if m == nil {
		return
	}
	m.observe(m.queues, source, "", duration)
}

// ObserveCron records one cron run duration.
func (m *Histograms) ObserveCron(status string, duration time.Duration) {
	if m == nil {
		return
	}
	m.observe(m.cron, status, "", duration)
}

func (m *Histograms) observe(target map[histogramKey]*durationHistogram, first, second string, duration time.Duration) {
	if m == nil {
		return
	}
	first = strings.TrimSpace(first)
	second = strings.TrimSpace(second)
	if first == "" {
		first = "unknown"
	}
	if second == "" {
		second = "unknown"
	}
	m.mu.Lock()
	key := histogramKey{first: first, second: second}
	histogram := target[key]
	if histogram == nil {
		histogram = newDurationHistogram()
		target[key] = histogram
	}
	histogram.observe(duration.Seconds())
	m.mu.Unlock()
}

// ObservePolicyDecision increments the bounded decision counter.
func (m *Histograms) ObservePolicyDecision(decision, risk, ruleID string) {
	if m == nil {
		return
	}
	decision = strings.TrimSpace(decision)
	if decision == "" {
		decision = "unknown"
	}
	risk = strings.TrimSpace(risk)
	if risk == "" {
		risk = "unknown"
	}
	m.mu.Lock()
	m.policyDecisions[histogramKey{first: decision, second: risk}]++
	m.mu.Unlock()
}

// ObservePolicyApprovalWait records one approval interaction duration.
func (m *Histograms) ObservePolicyApprovalWait(decision string, duration time.Duration) {
	if m == nil {
		return
	}
	m.observe(m.policyApprovalWait, decision, "", duration)
}

// ObservePolicyHashMismatch records an execution-resource integrity failure.
func (m *Histograms) ObservePolicyHashMismatch(tool string) {
	if m == nil {
		return
	}
	tool = strings.TrimSpace(tool)
	if tool == "" {
		tool = "unknown"
	}
	m.mu.Lock()
	m.policyHashMismatches[tool]++
	m.mu.Unlock()
}

// ObservePolicyMismatch records one shadow policy comparison mismatch. The
// method intentionally accepts only bounded decision labels and the tool name.
func (m *Histograms) ObservePolicyMismatch(tool, primary, baseline string) {
	if m == nil {
		return
	}
	key := mismatchKey{
		tool: strings.TrimSpace(tool), primary: strings.TrimSpace(primary),
		baseline: strings.TrimSpace(baseline),
	}
	if key.tool == "" {
		key.tool = "unknown"
	}
	m.mu.Lock()
	m.policyMismatches[key]++
	m.mu.Unlock()
}

func (m *Histograms) Render(b *strings.Builder) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	renderHistogramFamily(b, "shelton_turn_duration_seconds", "Turn duration in seconds.", "source", "status", m.turns)
	renderHistogramFamily(b, "shelton_provider_request_duration_seconds", "Provider request duration in seconds.", "provider", "status", m.provider)
	renderHistogramFamily(b, "shelton_tool_call_duration_seconds", "Tool call duration in seconds.", "tool", "status", m.tools)
	renderHistogramFamily(b, "shelton_queue_wait_seconds", "Queue wait before claim in seconds.", "source", "", m.queues)
	renderHistogramFamily(b, "shelton_cron_run_duration_seconds", "Cron run duration in seconds.", "status", "", m.cron)
	renderHistogramFamily(b, "shelton_policy_approval_wait_seconds", "Policy approval wait duration in seconds.", "decision", "", m.policyApprovalWait)
	renderPolicyDecisions(b, m.policyDecisions)
	renderPolicyHashMismatches(b, m.policyHashMismatches)
	renderPolicyMismatches(b, m.policyMismatches)
}

func renderPolicyDecisions(b *strings.Builder, series map[histogramKey]uint64) {
	if len(series) == 0 {
		return
	}
	writeHelpType(b, "shelton_policy_decisions_total", "counter",
		"Policy decisions by outcome and risk.")
	keys := make([]histogramKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].first != keys[j].first {
			return keys[i].first < keys[j].first
		}
		return keys[i].second < keys[j].second
	})
	for _, key := range keys {
		fmt.Fprintf(b, "shelton_policy_decisions_total{decision=\"%s\",risk=\"%s\"} %d\n",
			escapeLabel(key.first), escapeLabel(key.second), series[key])
	}
}

func renderPolicyHashMismatches(b *strings.Builder, series map[string]uint64) {
	if len(series) == 0 {
		return
	}
	writeHelpType(b, "shelton_policy_hash_mismatch_total", "counter",
		"Execution-time policy resource binding mismatches.")
	keys := make([]string, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(b, "shelton_policy_hash_mismatch_total{tool=\"%s\"} %d\n",
			escapeLabel(key), series[key])
	}
}

func renderPolicyMismatches(b *strings.Builder, series map[mismatchKey]uint64) {
	if len(series) == 0 {
		return
	}
	writeHelpType(b, "shelton_policy_mismatch_total", "counter",
		"Shadow policy comparisons whose primary and legacy decisions differed.")
	keys := make([]mismatchKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].tool != keys[j].tool {
			return keys[i].tool < keys[j].tool
		}
		if keys[i].primary != keys[j].primary {
			return keys[i].primary < keys[j].primary
		}
		return keys[i].baseline < keys[j].baseline
	})
	for _, key := range keys {
		fmt.Fprintf(b, "shelton_policy_mismatch_total{tool=\"%s\",primary=\"%s\",baseline=\"%s\"} %d\n",
			escapeLabel(key.tool), escapeLabel(key.primary), escapeLabel(key.baseline), series[key])
	}
}

func renderHistogramFamily(b *strings.Builder, name, help, firstLabel, secondLabel string,
	series map[histogramKey]*durationHistogram,
) {
	if len(series) == 0 {
		return
	}
	writeHelpType(b, name, "histogram", help)
	keys := make([]histogramKey, 0, len(series))
	for key := range series {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].first != keys[j].first {
			return keys[i].first < keys[j].first
		}
		return keys[i].second < keys[j].second
	})
	for _, key := range keys {
		histogram := series[key]
		labels := firstLabel + "=\"" + escapeLabel(key.first) + "\""
		if secondLabel != "" {
			labels += "," + secondLabel + "=\"" + escapeLabel(key.second) + "\""
		}
		for index, upper := range histogram.buckets {
			fmt.Fprintf(b, "%s_bucket{%s,le=\"%g\"} %d\n", name, labels, upper, histogram.counts[index])
		}
		fmt.Fprintf(b, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, labels, histogram.count)
		fmt.Fprintf(b, "%s_sum{%s} %.6f\n", name, labels, histogram.sum)
		fmt.Fprintf(b, "%s_count{%s} %d\n", name, labels, histogram.count)
	}
}

func writeHelpType(b *strings.Builder, name, kind, help string) {
	fmt.Fprintf(b, "# HELP %s %s\n", name, help)
	fmt.Fprintf(b, "# TYPE %s %s\n", name, kind)
}

func escapeLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	return value
}
