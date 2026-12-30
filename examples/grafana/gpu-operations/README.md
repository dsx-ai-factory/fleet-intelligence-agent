# GPU Operations Dashboard

This example provides a Grafana dashboard for NVIDIA GPU and host
infrastructure telemetry exposed by Fleet Intelligence Agent and stored
in Prometheus.

## Dashboard contents

The dashboard is intended to show GPU-level telemetry:

-   GPU utilization
-   GPU temperature
-   GPU power draw
-   GPU framebuffer memory used
-   GPU framebuffer memory utilization
-   Fleet Intelligence Agent scrape availability
-   Host Infrastructure: CPU utilization, memory utilization and
    available memory, disk used, and network receive/transmit throughput.

The dashboard includes host/instance and GPU selectors so users can
filter results and distinguish GPUs across multiple scraped hosts.
Legends should retain the host/instance and GPU identity.

## Prerequisites

-   Grafana with a Prometheus data source configured.
-   Prometheus scraping Fleet Intelligence Agent's `/metrics` endpoint
    with the `fleet-intelligence-agent` job. See the
    [Fleet Intelligence Agent scrape setup](../../prometheus/gpu-health/README.md#configure-scraping).
-   Fleet Intelligence Agent configured to collect GPU metrics from DCGM
    and host CPU, memory, disk, and Ethernet metrics. The chart enables
    these components by default with `components: all`.

## Import

1.  Open Grafana.
2.  Go to **Dashboards → New → Import**.
3.  Import `fleet-intelligence-gpu-dashboard.json` from this directory.
4.  Select the Prometheus data source when prompted.
5.  Complete the import.

## Verify the metrics

Run these queries in Grafana Explore, or use the equivalent expressions
in the dashboard:

``` promql
up{job="fleet-intelligence-agent"}
```

``` promql
dcgm_fi_dev_gpu_util
```

``` promql
cpu_used_percent
```

The GPU and host queries use Fleet Intelligence Agent metric names. If a
panel reports **No data**, confirm that Prometheus is scraping the agent
and that the corresponding metric is available.



![GPU Operations Dashboard](screenshot.png)

## Multi-host behavior

Use the host/instance selector to inspect a single host or all available
hosts. Use the GPU selector to narrow the view to one or more GPU IDs.
Panel legends should include host/instance and GPU identity so that
series from different machines are not ambiguous.

Validate this behavior with Prometheus data from more than one GPU host
before claiming multi-host validation.

## Scope

Host Infrastructure panels query Fleet Intelligence Agent metrics:
`cpu_used_percent`, `memory_used_percent`, `memory_available_bytes`,
`disk_used_bytes`, `network_ethernet_rx_bytes`, and
`network_ethernet_tx_bytes`. If Prometheus is not scraping the agent or
the corresponding host telemetry component is disabled or unavailable,
the affected Host CPU Utilization, Host Memory Utilization, Host Memory
Available, Host Disk Used, Network Receive Throughput, and Network
Transmit Throughput panels show **No data**. These metrics come from the
agent, not Node Exporter.
