# Examples

This directory contains example configurations for GPU observability
with NVIDIA DCGM Exporter, Prometheus, and Grafana.

## Examples

-   [Grafana GPU Operations Dashboard](grafana/gpu-operations/README.md)
-   [Prometheus GPU Health](prometheus/gpu-health/README.md)

## Prerequisites

-   A Kubernetes cluster with NVIDIA GPUs available to workloads.
-   NVIDIA DCGM Exporter deployed and exposing Prometheus metrics.
-   Prometheus configured to scrape the DCGM Exporter.
-   Grafana configured with the Prometheus data source.

These examples focus on GPU telemetry and exporter health. They do not
require Node Exporter or host CPU, memory, disk, or network dashboards.

## Validation

Before importing the dashboard or enabling alerts, verify that
Prometheus can return data for:

``` promql
up{job="dcgm-exporter"}
```

``` promql
DCGM_FI_DEV_GPU_UTIL_RATIO
```

Metric names can differ by DCGM Exporter version and configuration.
Confirm the names exposed by your exporter before adapting queries.
