# Examples

This directory contains example configurations for GPU observability using
Fleet Intelligence Agent, Prometheus, and Grafana.

## Examples

-   [Grafana GPU Operations Dashboard](grafana/gpu-operations/README.md)
-   [Prometheus GPU Health](prometheus/gpu-health/README.md)

## Prerequisites

-   A Kubernetes cluster with NVIDIA GPUs available to workloads.
-   Fleet Intelligence Agent deployed on the GPU nodes and configured to
    collect GPU metrics from DCGM.
-   Prometheus configured to scrape the agent and load its alert rules.
-   kube-state-metrics scraped by Prometheus for the agent discovery
    alert.
-   Grafana configured with the Prometheus data source.

## Prometheus setup

Use the supplied
[GPU health Prometheus guide](prometheus/gpu-health/README.md) to configure
the agent's pod-reachable metrics endpoint and annotations, merge
`fleet-intelligence-scrape.yml` into Prometheus `scrape_configs`, and load
`fleet-intelligence-alerts.yml` through `rule_files`. The missing-discovery
alert requires the kube-state-metrics series for the agent DaemonSet.

## Validation

Before importing the dashboard or enabling alerts, verify that Prometheus
discovers and scrapes agent pods:

```promql
up{job="fleet-intelligence-agent"}
```

Check that GPU metrics collected by the agent are present:

```promql
dcgm_fi_dev_gpu_temp
```

Check that kube-state-metrics exposes the expected DaemonSet series before
enabling `FleetIntelligenceAgentMissingFromDiscovery`:

```promql
kube_daemonset_status_desired_number_scheduled{
  namespace="fleet-intelligence",
  daemonset="fleet-intelligence-agent"
}
```
