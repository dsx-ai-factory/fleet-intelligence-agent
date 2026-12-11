# GPU Operations Dashboard

This example provides a Grafana dashboard for NVIDIA GPU telemetry
collected by DCGM Exporter and stored in Prometheus.

## Dashboard contents

The dashboard is intended to show GPU-level telemetry:

-   GPU utilization
-   GPU temperature
-   GPU power draw
-   GPU framebuffer memory used
-   GPU framebuffer memory utilization
-   DCGM Exporter scrape availability

The dashboard includes host/instance and GPU selectors so users can
filter results and distinguish GPUs across multiple scraped hosts.
Legends should retain the host/instance and GPU identity.

## Prerequisites

-   Grafana with a Prometheus data source configured.
-   Prometheus scraping NVIDIA DCGM Exporter.
-   DCGM Exporter metrics available in Prometheus.

## Import

1.  Open Grafana.
2.  Go to **Dashboards → New → Import**.
3.  Import `gpu-operations.json` from this directory.
4.  Select the Prometheus data source when prompted.
5.  Complete the import.

## Verify the metrics

Run these queries in Grafana Explore, or use the equivalent expressions
in the dashboard:

``` promql
up{job="dcgm-exporter"}
```

``` promql
DCGM_FI_DEV_GPU_UTIL_RATIO
```

``` promql
DCGM_FI_DEV_GPU_TEMP_CELSIUS
```

``` promql
DCGM_FI_DEV_BOARD_POWER_WATTS
```

``` promql
DCGM_FI_DEV_FB_USED_BYTES
```

``` promql
DCGM_FI_DEV_FB_CAPACITY_BYTES
```

The memory utilization percentage can be calculated as:

``` promql
100 *
DCGM_FI_DEV_FB_USED_BYTES
/
DCGM_FI_DEV_FB_CAPACITY_BYTES
```

Metric names depend on the DCGM Exporter version and enabled collectors.
If a panel reports **No data**, first check the exact metric name in
Prometheus and update the query to match the metrics exposed by your
exporter.



![GPU Operations Dashboard](screenshot.png)

## Multi-host behavior

Use the host/instance selector to inspect a single host or all available
hosts. Use the GPU selector to narrow the view to one or more GPU IDs.
Panel legends should include host/instance and GPU identity so that
series from different machines are not ambiguous.

Validate this behavior with Prometheus data from more than one GPU host
before claiming multi-host validation.

## Scope

This dashboard focuses on GPU telemetry and DCGM Exporter availability.
Host CPU, host memory, filesystem, and network panels are intentionally
outside the scope of this example.
