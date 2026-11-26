package catalog

import (
	"context"
	"fmt"
	"strconv"

	"github.com/prometheus/client_golang/prometheus"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

type counterSource interface {
	Counters(ctx context.Context) (entities.CatalogCounters, error)
}

// metrics exposes the database counters; the values are snapshots refreshed by a timer.
type metrics struct {
	queue    *prometheus.GaugeVec
	products *prometheus.GaugeVec
	errors   *prometheus.GaugeVec
}

func newMetrics(registry *prometheus.Registry) *metrics {
	m := &metrics{
		queue: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ai_forge_catalog_queue_size",
			Help: "Catalog work rows by priority and state (queued, leased, gave_up).",
		}, []string{"priority", "state"}),
		products: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ai_forge_catalog_products",
			Help: "Processed catalog products by state (total, priced, removed).",
		}, []string{"state"}),
		errors: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ai_forge_catalog_errors",
			Help: "Catalog work rows holding an error, by error class.",
		}, []string{"reason"}),
	}
	registry.MustRegister(m.queue, m.products, m.errors)

	return m
}

func (m *metrics) collect(ctx context.Context, source counterSource) error {
	counters, err := source.Counters(ctx)
	if err != nil {
		return fmt.Errorf("reading catalog counters: %w", err)
	}

	m.queue.Reset()
	for state, values := range map[string]map[int]int64{
		"queued": counters.Queued, "leased": counters.Leased, "gave_up": counters.GaveUp,
	} {
		for priority, count := range values {
			m.queue.WithLabelValues(strconv.Itoa(priority), state).Set(float64(count))
		}
	}

	m.products.WithLabelValues("total").Set(float64(counters.Products))
	m.products.WithLabelValues("priced").Set(float64(counters.Priced))
	m.products.WithLabelValues("removed").Set(float64(counters.Removed))

	m.errors.Reset()
	for reason, count := range counters.Errors {
		m.errors.WithLabelValues(reason).Set(float64(count))
	}

	return nil
}
