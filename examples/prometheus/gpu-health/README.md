# GPU Health --- Prometheus Configuration and Alerts

This example contains Prometheus configuration for scraping NVIDIA DCGM
Exporter and alert rules for GPU monitoring availability.

## Prerequisites

-   Prometheus running in the cluster.
-   NVIDIA DCGM Exporter deployed and exposing its metrics endpoint.
-   Prometheus service discovery configured to discover the DCGM
    Exporter endpoint.

## Files

This directory is intended to contain:

-   `prometheus-scrape.yaml` --- scrape job for DCGM Exporter.
-   `gpu-health-rules.yaml` --- alerting rules for DCGM Exporter
    availability and GPU health.

Keep the scrape job and alert rule files alongside this README so they
can be reviewed and applied together.

## Scrape configuration

The scrape job must discover the DCGM Exporter service endpoint and
scrape its Prometheus metrics port. For Kubernetes endpoint discovery,
constrain discovery to the namespace and service used by the deployment,
and keep the intended metrics port.

Example structure (adjust namespace, service name, and port name to
match the deployment):

``` yaml
- job_name: dcgm-exporter
  kubernetes_sd_configs:
    - role: endpoints
      namespaces:
        names:
          - gpu-monitoring
  relabel_configs:
    - source_labels: [__meta_kubernetes_service_name]
      action: keep
      regex: dcgm-exporter
    - source_labels: [__meta_kubernetes_endpoint_port_name]
      action: keep
      regex: metrics
```

Add this job to the Prometheus scrape configuration using the mechanism
supported by your Prometheus installation (for example, Helm chart
values or a mounted configuration file).

## Verify scraping

Check that the exporter target is healthy:

``` promql
up{job="dcgm-exporter"}
```

A value of `1` indicates that Prometheus successfully scraped the
target. A value of `0` indicates a scrape failure.

Check that GPU metrics are present:

``` promql
DCGM_FI_DEV_GPU_UTIL_RATIO
```

Other useful metrics, when exposed by the installed DCGM Exporter
version, include:

``` promql
DCGM_FI_DEV_GPU_TEMP_CELSIUS
DCGM_FI_DEV_BOARD_POWER_WATTS
DCGM_FI_DEV_FB_USED_BYTES
DCGM_FI_DEV_FB_CAPACITY_BYTES
```

## Alerting

The alert rules in `gpu-health-rules.yaml` should cover at least:

-   **DCGM exporter scrape failure:** alert when the discovered exporter
    target reports `up == 0` for the configured duration.
-   **DCGM exporter missing from discovery:** alert when the expected
    exporter target disappears entirely from Prometheus service
    discovery. An `up == 0` rule alone does not detect a target that is
    no longer discovered.

The missing-target rule must use an explicit expected-target signal,
such as the desired number of exporter pods/endpoints from Kubernetes
state metrics or another reliable inventory signal. Do not assume that
`absent(up{job="dcgm-exporter"})` alone can distinguish an exporter
outage from a Prometheus discovery/configuration problem.

If the rule depends on kube-state-metrics, document that dependency and
ensure Prometheus scrapes the required kube-state-metrics series.


## Security and deployment notes

-   Restrict access to the DCGM Exporter metrics endpoint to Prometheus
    and other explicitly authorized monitoring components.
-   Do not expose metrics endpoints publicly.
-   Adapt namespaces, service names, labels, and port names to the
    actual deployment.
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
