# GPU Health --- Prometheus Configuration and Alerts

This example configures Prometheus to scrape GPU and system metrics from
Fleet Intelligence Agent and load alerts for agent availability and GPU
health.

## Prerequisites

-   Fleet Intelligence Agent deployed as a DaemonSet in the
    `fleet-intelligence` namespace, with GPU metrics enabled and access to
    DCGM.
-   Prometheus running in the cluster with Kubernetes pod discovery
    configured.
-   kube-state-metrics scraped by Prometheus for the
    `FleetIntelligenceAgentMissingFromDiscovery` alert.

The scrape job connects to each agent pod at its IP on port `15133`.
Configure the agent to listen on a pod-reachable address (for example,
`0.0.0.0:15133`); the Helm chart's default listener is localhost-only.
Annotate agent pods so the supplied scrape job discovers them:

```yaml
listenAddress: 0.0.0.0:15133
podAnnotations:
  prometheus.io/scrape: "true"
  prometheus.io/path: /metrics
  prometheus.io/port: "15133"
```

## Files

-   `fleet-intelligence-scrape.yml` --- Prometheus scrape job for Fleet
    Intelligence Agent pods.
-   `fleet-intelligence-alerts.yml` --- alerting rules for agent
    availability, discovery, and GPU health.

## Configure scraping

Add the list item from `fleet-intelligence-scrape.yml` to the
`scrape_configs` section of your Prometheus configuration. It uses
Kubernetes pod discovery in the `fleet-intelligence` namespace, selects
pods owned by the `fleet-intelligence-agent` DaemonSet and running pods
with `prometheus.io/scrape: "true"`, and reads the metrics path and port
from pod annotations. Merge it with your existing configuration rather
than replacing it.

Apply the updated Prometheus configuration using the mechanism supported
by your installation, such as Helm values or a mounted configuration
file.

## Load alert rules

Make `fleet-intelligence-alerts.yml` available to Prometheus, then add
its mounted path to the top-level `rule_files` configuration. For
example:

```yaml
rule_files:
  - /etc/prometheus/rules/fleet-intelligence-alerts.yml
```

Reload or restart Prometheus as required by your installation, then
confirm the rules appear on its Rules page. The missing-discovery alert
requires Prometheus to scrape the expected kube-state-metrics series;
check that it is present before enabling the rule:

```promql
kube_daemonset_status_desired_number_scheduled{
  namespace="fleet-intelligence",
  daemonset="fleet-intelligence-agent"
}
```

## Verify scraping

Check that Prometheus discovers and successfully scrapes the agent:

```promql
up{job="fleet-intelligence-agent"}
```

Each discovered, healthy agent target should return `1`. A `0` indicates
a scrape failure; no series indicates that no matching target is
discovered.

Check that the agent exposes GPU metrics used by the supplied rules:

```promql
dcgm_fi_dev_gpu_temp
```

```promql
dcgm_fi_dev_fb_used_percent
```

Metric series can be absent when no GPU data is available. The
`FleetIntelligenceAgentDown` and
`FleetIntelligenceAgentMissingFromDiscovery` rules additionally require
the corresponding scrape targets and kube-state-metrics data.

## Security and deployment notes

-   Restrict access to the agent metrics endpoint to Prometheus and
    other explicitly authorized monitoring components.
-   Do not expose metrics endpoints publicly.
-   Review the rendered Prometheus configuration and target status after
    applying changes.

# Adjust both selectors to match the labels in your cluster.
```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: fleet-intelligence-agent-metrics-ingress
  namespace: fleet-intelligence
spec:
  podSelector:
    matchLabels:
      app.kubernetes.io/name: fleet-intelligence-agent
  policyTypes: [Ingress]
  ingress:
  - from:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: monitoring
      podSelector:
        matchLabels:
          app.kubernetes.io/name: prometheus
    ports:
    - protocol: TCP
      port: 15133
```
