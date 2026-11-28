package procurement

import (
	"context"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

const (
	sourceLabel = "source"
	stageLabel  = "stage"
)

type Metrics struct {
	lastPoll   *prometheus.GaugeVec
	discovery  *prometheus.HistogramVec
	duration   *prometheus.HistogramVec
	failures   *prometheus.CounterVec
	backlog    *prometheus.GaugeVec
	pdfResults *prometheus.CounterVec
}

func NewMetrics(registry *prometheus.Registry) *Metrics {
	metrics := &Metrics{
		lastPoll: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ai_forge_procurement_last_poll_success_timestamp_seconds",
			Help: "Unix time of the last successful marketplace poll for each mode.",
		}, []string{sourceLabel, "mode"}),
		discovery: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "ai_forge_procurement_observed_publication_age_seconds",
			Help:    "Time between publication and observation in successful incremental list pages.",
			Buckets: []float64{60, 300, 900, 1800, 3600, 10800, 21600, 86400},
		}, []string{sourceLabel}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "ai_forge_procurement_work_duration_seconds",
			Help:    "Time spent processing an acquired procurement job.",
			Buckets: prometheus.DefBuckets,
		}, []string{sourceLabel, stageLabel}),
		failures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ai_forge_procurement_errors_total",
			Help: "Errors by configured marketplace and processing stage.",
		}, []string{sourceLabel, stageLabel}),
		backlog: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ai_forge_procurement_work_pending",
			Help: "Number of unfinished procurement jobs, including scheduled retries.",
		}, []string{sourceLabel, stageLabel}),
		pdfResults: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ai_forge_procurement_attachment_pdf_results_total",
			Help: "Completed attachment PDF jobs by outcome and terminal failure reason.",
		}, []string{"status", "reason"}),
	}
	registry.MustRegister(metrics.lastPoll, metrics.discovery, metrics.duration, metrics.failures, metrics.backlog,
		metrics.pdfResults)

	return metrics
}

func (m *Manager) SetMetrics(metrics *Metrics) {
	m.metrics = metrics
}

func (m *Manager) CollectMetrics(ctx context.Context) error {
	if m.metrics == nil {
		return nil
	}
	backlog, err := m.store.ProcurementBacklog(ctx)
	if err != nil {
		return fmt.Errorf("collecting procurement backlog: %w", err)
	}

	for id := range m.sources {
		m.metrics.backlog.WithLabelValues(id, string(entities.ProcurementStageCard)).Set(0)
		m.metrics.backlog.WithLabelValues(id, string(entities.ProcurementStageAttachment)).Set(0)
	}
	pdfPending := int64(0)
	for _, row := range backlog {
		if row.Stage == entities.ProcurementStageAttachmentPDF {
			pdfPending += row.Pending
			continue
		}
		if _, enabled := m.sources[row.Source]; enabled {
			m.metrics.backlog.WithLabelValues(row.Source, string(row.Stage)).Set(float64(row.Pending))
		}
	}
	m.metrics.backlog.WithLabelValues("all", string(entities.ProcurementStageAttachmentPDF)).Set(float64(pdfPending))

	return nil
}

func (m *Manager) observeAttachmentPDFResult(status, reason string) {
	if m.metrics != nil {
		m.metrics.pdfResults.WithLabelValues(status, reason).Inc()
	}
}

func (m *Manager) observePoll(poll entities.ProcurementPoll, err error) {
	if m.metrics == nil {
		return
	}
	if err != nil {
		m.metrics.failures.WithLabelValues(poll.Source, "discovery").Inc()
		return
	}
	m.metrics.lastPoll.WithLabelValues(poll.Source, string(poll.Mode)).SetToCurrentTime()
}

func (m *Manager) observeDiscovery(poll entities.ProcurementPoll, records []entities.ProcurementSummary) {
	if m.metrics == nil || poll.Mode != entities.ProcurementPollIncremental {
		return
	}
	now := time.Now()
	age := m.metrics.discovery.WithLabelValues(poll.Source)
	for _, record := range records {
		if record.PublishedAt != nil {
			age.Observe(max(0, now.Sub(*record.PublishedAt).Seconds()))
		}
	}
}

func (m *Manager) observeWork(claim entities.ProcurementClaim, started time.Time, err error) {
	if m.metrics == nil {
		return
	}
	stage := string(claim.Stage)
	m.metrics.duration.WithLabelValues(claim.Key.Source, stage).Observe(time.Since(started).Seconds())
	if err != nil {
		m.metrics.failures.WithLabelValues(claim.Key.Source, stage).Inc()
	}
}
