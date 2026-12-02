// SPDX-FileCopyrightText: Copyright (c) 2026, NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package metrics

import (
	"context"
	"math"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/protobuf/proto"
)

// ResettableCollector is a collector of sampled values that can discard its
// previous readings. Cumulative, event-driven counters must not be reset this way.
type ResettableCollector interface {
	prometheus.Collector
	Reset()
}

// SnapshotCollector publishes the samples from the latest completed collection.
// Its sources are staging collectors and must not also be registered directly.
// Scrapes keep reading the previous immutable snapshot while a check is running.
type SnapshotCollector struct {
	collectionMu sync.Mutex
	sources      []ResettableCollector

	mu         sync.RWMutex
	generation uint64
	current    []prometheus.Metric
}

type snapshotMetric struct {
	desc  *prometheus.Desc
	value *dto.Metric
}

// NewSnapshotCollector groups gauges and externally sampled absolute counters
// that share a collection lifecycle. Metric descriptors and types are preserved.
func NewSnapshotCollector(sources ...ResettableCollector) *SnapshotCollector {
	return &SnapshotCollector{sources: append([]ResettableCollector(nil), sources...)}
}

// Begin starts an exclusive collection into empty staging collectors. Call the
// returned function on every exit, normally with defer, to publish valid partial
// results or an empty snapshot. Missing readings never inherit previous values.
// A canceled context discards the collection; nil is treated as uncanceled.
func (s *SnapshotCollector) Begin(ctx context.Context) func() {
	s.collectionMu.Lock()
	s.mu.RLock()
	generation := s.generation
	s.mu.RUnlock()
	for _, source := range s.sources {
		source.Reset()
	}

	var once sync.Once
	return func() {
		once.Do(func() {
			defer s.collectionMu.Unlock()
			var current []prometheus.Metric
			if ctx == nil || ctx.Err() == nil {
				current = s.collect()
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if generation != s.generation {
				return
			}
			if ctx != nil && ctx.Err() != nil {
				current = nil
			}
			s.current = current
		})
	}
}

// Clear removes published samples and invalidates any in-flight collection. It
// does not wait for filesystem or hardware reads, so shutdown remains responsive.
func (s *SnapshotCollector) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	s.current = nil
}

// Describe implements prometheus.Collector, including before the first sample.
func (s *SnapshotCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, source := range s.sources {
		source.Describe(ch)
	}
}

// Collect implements prometheus.Collector without waiting for a running check.
func (s *SnapshotCollector) Collect(ch chan<- prometheus.Metric) {
	s.mu.RLock()
	current := s.current
	s.mu.RUnlock()
	for _, metric := range current {
		ch <- metric
	}
}

func (s *SnapshotCollector) collect() []prometheus.Metric {
	ch := make(chan prometheus.Metric)
	go func() {
		defer close(ch)
		for _, source := range s.sources {
			source.Collect(ch)
		}
	}()

	var current []prometheus.Metric
	for metric := range ch {
		value := &dto.Metric{}
		if err := metric.Write(value); err != nil {
			current = append(current, prometheus.NewInvalidMetric(metric.Desc(), err))
			continue
		}
		if gauge := value.GetGauge(); gauge != nil && !finiteSample(gauge.GetValue()) {
			continue
		}
		if counter := value.GetCounter(); counter != nil && (!finiteSample(counter.GetValue()) || counter.GetValue() < 0) {
			continue
		}
		current = append(current, snapshotMetric{desc: metric.Desc(), value: proto.Clone(value).(*dto.Metric)})
	}
	return current
}

func finiteSample(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0)
}

func (m snapshotMetric) Desc() *prometheus.Desc { return m.desc }

func (m snapshotMetric) Write(out *dto.Metric) error {
	proto.Reset(out)
	proto.Merge(out, m.value)
	return nil
}
