// SPDX-License-Identifier: Apache-2.0
// Copyright The HeimdallOS Authors.

package service

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type metrics struct {
	builds        *prometheus.CounterVec
	buildDuration *prometheus.HistogramVec
	cacheHits     *prometheus.CounterVec
}

func newMetrics() *metrics {
	return &metrics{
		builds: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "image_builder_builds_total",
			Help: "Imager runs by image kind and result.",
		}, []string{"kind", "result"}),
		buildDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "image_builder_build_duration_seconds",
			Help:    "Duration of imager runs by image kind.",
			Buckets: []float64{15, 30, 60, 120, 300, 600, 1200},
		}, []string{"kind"}),
		cacheHits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "image_builder_cache_hits_total",
			Help: "Requests answered from the cache by image kind.",
		}, []string{"kind"}),
	}
}

func (m *metrics) observeBuild(kind string, start time.Time, err error) {
	result := "success"
	if err != nil {
		result = "failure"
	}

	m.builds.WithLabelValues(kind, result).Inc()
	m.buildDuration.WithLabelValues(kind).Observe(time.Since(start).Seconds())
}

// Collectors returns the metrics of the service for registration.
func (s *Service) Collectors() []prometheus.Collector {
	return []prometheus.Collector{s.metrics.builds, s.metrics.buildDuration, s.metrics.cacheHits}
}
