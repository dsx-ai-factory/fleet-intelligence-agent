# Fleet Intelligence Agent – Prometheus and Grafana Observability

This example demonstrates end-to-end GPU observability using the Fleet Intelligence Agent's Prometheus metrics endpoint.

## What's Included

### 1. Grafana Dashboard

Organized into dedicated sections:

- **Fleet Overview:** GPU utilization, temperature, power, and memory.
- **GPU Performance:** Utilization, power consumption, temperature, and clock frequencies.
- **GPU Memory & Capacity:** Framebuffer memory used, free, total, and utilization.
- **GPU Reliability & Profiling:** ECC errors, PCIe replay counters, SM activity, and DRAM activity.
- **Host Infrastructure:** CPU, memory, disk, and network monitoring.

### 2. Prometheus Integration

- Prometheus scrape configuration for Fleet Intelligence Agent metrics.
- Supports Kubernetes deployments through annotated Pod Discovery (`role: pod`).
- Discovers each DaemonSet agent pod independently.
- Supports standalone GPU servers through Prometheus static targets.
- Scrapes the `/metrics` endpoint on port `15133`.
- Preserves pod, node, and namespace labels for Kubernetes target identification.
- Uses a consistent `fleet-intelligence-agent` job name across both deployment methods.
- Supports Helm `podAnnotations` for Kubernetes Prometheus discovery.
- Uses a 30-second scrape interval in the example configurations.

### 3. Prometheus Alert Rules

Includes rules for:

- GPU temperature thresholds.
- GPU memory pressure.
- GPU power consumption relative to enforced power limits.
- Double-bit ECC errors.
- PCIe replay counter increases.
- Fleet Intelligence Agent availability.

### 4. Documentation

- Architecture overview.
- Kubernetes and standalone installation and configuration steps.
- Grafana dashboard import instructions.
- PromQL validation examples.
- Troubleshooting guide.

---

## Architecture

### Kubernetes Deployment

```text
                 NVIDIA GPU
                     |
                     v
              DCGM HostEngine
                  :5555
                     |
                     v
          Fleet Intelligence Agent
             (DaemonSet Pods)
                     |
               /metrics :15133
                     |
                     v
          Prometheus Kubernetes SD
             (role: pod discovery)
                     |
             Individual Pod Targets
                     |
                     v
                Prometheus
                  /     \
                 v       v
              Grafana  Alert Rules
              Dashboard
```

### Standalone Deployment

```text
       NVIDIA GPU             NVIDIA GPU
           |                      |
           v                      v
     DCGM HostEngine        DCGM HostEngine
           |                      |
           v                      v
    Fleet Intelligence     Fleet Intelligence
         Agent                   Agent
           |                      |
     /metrics :15133        /metrics :15133
           |                      |
           +----------+-----------+
                      |
                      v
              Prometheus
             Static Targets
                      |
                +-----+-----+
                |           |
                v           v
             Grafana    Alert Rules
             Dashboard
```

**Port distinction:**

- `5555`: DCGM HostEngine connection used by the agent.
- `15133`: Fleet Intelligence Agent Prometheus metrics endpoint.

Kubernetes deployments discover each agent pod independently using its pod IP and metrics port. Standalone deployments use explicitly configured static targets.

---

## Deployment Option 1: Kubernetes

### Prerequisites

- Kubernetes cluster with NVIDIA Fleet Intelligence Agent deployed as a DaemonSet.
- Prometheus installed in the cluster.
- Grafana installed and connected to Prometheus.
- Prometheus service account with permission to list and watch pods in the target namespace.
- Agent metrics endpoint reachable from Prometheus.

### Step 1: Configure Agent Pod Annotations

The Fleet Intelligence Helm chart supports `podAnnotations`.

Add the following annotations to your Helm values:

```yaml
podAnnotations:
  prometheus.io/scrape: "true"
  prometheus.io/path: "/metrics"
  prometheus.io/port: "15133"
listenAddress: "0.0.0.0:15133"
```

Apply the updated values using your existing Helm release configuration.

For example:

```bash
helm upgrade fleet-intelligence-agent \
  <chart-reference> \
  -n fleet-intelligence \
  -f values.yaml
```

These annotations are applied to the DaemonSet pod template and allow Prometheus to discover each agent pod independently.

### Step 2: Configure Prometheus Pod Discovery

Use the scrape configuration from:

`prometheus/fleet-intelligence-scrape.yml`

The configuration discovers running pods in the `fleet-intelligence` namespace and selects pods annotated for scraping.

```yaml
- job_name: fleet-intelligence-agent
  scrape_interval: 30s
  scrape_timeout: 10s
  metrics_path: /metrics

  kubernetes_sd_configs:
    - role: pod
      namespaces:
        names:
          - fleet-intelligence

  relabel_configs:
    - source_labels:
        - __meta_kubernetes_pod_annotation_prometheus_io_scrape
      action: keep
      regex: "true"

    - source_labels:
        - __meta_kubernetes_pod_phase
      action: keep
      regex: Running

    - source_labels:
        - __meta_kubernetes_pod_annotation_prometheus_io_path
      action: replace
      target_label: __metrics_path__
      regex: (.+)

    - source_labels:
        - __meta_kubernetes_pod_ip
        - __meta_kubernetes_pod_annotation_prometheus_io_port
      action: replace
      target_label: __address__
      regex: (.+);(\d+)
      replacement: $1:$2

    - source_labels: [__meta_kubernetes_namespace]
      target_label: namespace

    - source_labels: [__meta_kubernetes_pod_name]
      target_label: pod

    - source_labels: [__meta_kubernetes_pod_node_name]
      target_label: node
```

Apply the configuration using the appropriate Prometheus deployment or Helm configuration mechanism.

**Important:** Prometheus Kubernetes service discovery requires API permissions to list and watch pods. Ensure the Prometheus service account has the required RBAC permissions in the target namespace.

### Step 3: Validate Prometheus Targets

Navigate to:

`http://<prometheus-address>:9090/targets`

Verify that:

- Job: `fleet-intelligence-agent`
- Each running agent pod appears as an independent target.
- Target address uses the individual pod IP and port `15133`.
- Target health: `UP`.
- Target labels include `pod`, `node`, and `namespace`.

### Step 4: Import Grafana Dashboard

1. Open Grafana.
2. Navigate to **Dashboards → New → Import**.
3. Upload `grafana/dashboards/fleet-intelligence-gpu-dashboard.json`.
4. Select the configured Prometheus data source.
5. Import the dashboard.
6. Select the GPU variable to filter GPU-specific metrics.

### Step 5: Configure Prometheus Alert Rules

Load the provided `prometheus/fleet-intelligence-alerts.yml` through the supported Prometheus rule configuration mechanism.

Verify loaded rules at:

`http://<prometheus-address>:9090/rules`

External notification delivery is outside the scope of this example.

---

## Deployment Option 2: Standalone GPU Servers

The Fleet Intelligence Agent can also run directly on standalone GPU servers without Kubernetes.

In this deployment model, Prometheus uses static targets instead of Kubernetes service discovery.

For detailed listener configuration and security considerations, see the [Exposing the Agent for External Monitoring](../docs/usage.md#exposing-the-agent-for-external-monitoring) section in the usage guide.

### Step 1: Start the Agent with a TCP Listener

On each standalone GPU server, expose the agent metrics endpoint:

```bash
sudo fleetint run --listen-address=0.0.0.0:15133
```

The agent exposes Prometheus metrics at:

```text
http://<gpu-server-ip>:15133/metrics
```

Ensure port `15133` is reachable from the Prometheus server. Restrict access using your firewall or network security controls.

For persistent service configuration, follow the agent's existing service and configuration guidance.

### Step 2: Configure Prometheus Static Targets

Add the following scrape job to your Prometheus configuration:

```yaml
scrape_configs:
  - job_name: fleet-intelligence-agent
    scrape_interval: 30s
    scrape_timeout: 10s
    metrics_path: /metrics
    static_configs:
      - targets:
          - gpu-server-1:15133
          - gpu-server-2:15133
          - gpu-server-3:15133
```

**Important:** The job name must remain `fleet-intelligence-agent` so the existing `FleetIntelligenceAgentDown` availability alert also applies to standalone targets.

Replace the example hostnames with the actual DNS names or IP addresses of your GPU servers.

### Step 3: Validate Standalone Targets

Open:

`http://<prometheus-address>:9090/targets`

Verify that:

- Job: `fleet-intelligence-agent`
- Each standalone GPU server appears as a target.
- Target health is `UP`.
- The `/metrics` endpoint is reachable.

You can also validate using PromQL:

```promql
up{job="fleet-intelligence-agent"}
```

### Deployment Options

| Deployment | Discovery mechanism |
|---|---|
| Kubernetes | Kubernetes Pod Discovery (`role: pod`) |
| Standalone | Prometheus static targets |

Both deployment methods use the same job name and can use the same Grafana dashboards and Prometheus alert rules.

---

## Grafana Dashboard

The Grafana Operations Center dashboard includes 31 panels across five sections:

- Fleet Overview
- GPU Performance
- GPU Memory & Capacity
- GPU Reliability & Profiling
- Host Infrastructure

The dashboard supports GPU selection and uses Prometheus as its data source.

---

## Validation

### Kubernetes: Verify Agent Pods and Annotations

```bash
kubectl get pods -n fleet-intelligence -o wide
```

Verify the Prometheus annotations:

```bash
kubectl get pods -n fleet-intelligence \
  -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.metadata.annotations.prometheus\.io/scrape}{" "}{.metadata.annotations.prometheus\.io/port}{"\n"}{end}'
```

### Kubernetes: Verify Agent Metrics

Retrieve an agent pod IP:

```bash
kubectl get pods -n fleet-intelligence -o wide
```

From a test pod in the same cluster, query the individual agent pod IP:

```bash
curl -fsS http://<agent-pod-ip>:15133/metrics
```

### Standalone: Verify Agent Metrics

From the Prometheus server or another host with network access:

```bash
curl -fsS http://<gpu-server-ip>:15133/metrics
```

### Verify GPU Metrics in Prometheus

Execute the following PromQL queries:

```promql
dcgm_fi_dev_gpu_util
```

```promql
dcgm_fi_dev_gpu_temp
```

```promql
dcgm_fi_dev_power_usage
```

```promql
dcgm_fi_dev_fb_used_percent * 100
```

### Verify Per-Agent Target Identity

In Prometheus, open:

`http://<prometheus-address>:9090/targets`

For Kubernetes, check that each agent pod appears separately under the `fleet-intelligence-agent` job.

For standalone deployments, check that each configured GPU server appears as a target under the same job.

You can inspect the targets using:

```promql
up{job="fleet-intelligence-agent"}
```

The `pod`, `node`, and `namespace` labels distinguish Kubernetes agent targets. Standalone targets are identified by their configured static target addresses.

### Validation Checklist

- [ ] Agent DaemonSet pods are running (Kubernetes).
- [ ] Prometheus scrape annotations are present on agent pods (Kubernetes).
- [ ] Standalone agents are listening on the configured TCP port.
- [ ] Metrics endpoint returns Prometheus exposition data.
- [ ] Prometheus service account has the required pod discovery permissions (Kubernetes).
- [ ] Each Kubernetes agent pod is discovered as an independent target.
- [ ] Kubernetes target addresses use individual pod IPs and port `15133`.
- [ ] Standalone targets are configured using static targets.
- [ ] Prometheus targets report `UP`.
- [ ] GPU metrics return expected series.
- [ ] Grafana data source connectivity succeeds.
- [ ] Dashboard imports successfully.
- [ ] Dashboard panels display available metrics.
- [ ] Prometheus alert rules load successfully.

---

## Troubleshooting

### 1. Prometheus Does Not Discover Kubernetes Agent Pods

**Possible causes:**

- Missing Prometheus scrape annotations.
- Incorrect namespace in Kubernetes service discovery.
- Insufficient Prometheus RBAC permissions.
- Agent pods are not in the Running phase.

**Troubleshooting:**

```bash
kubectl get pods -n fleet-intelligence --show-labels

kubectl get pods -n fleet-intelligence \
  -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.metadata.annotations.prometheus\.io/scrape}{"\n"}{end}'
```

Check Prometheus service account permissions:

```bash
kubectl auth can-i list pods \
  --as=system:serviceaccount:monitoring:prometheus \
  -n fleet-intelligence

kubectl auth can-i watch pods \
  --as=system:serviceaccount:monitoring:prometheus \
  -n fleet-intelligence
```

Adjust the service account name and namespace to match your Prometheus installation.

### 2. Standalone Prometheus Target Is DOWN

**Possible causes:**

- Agent is listening only on `127.0.0.1`.
- Incorrect target hostname or IP address.
- Incorrect metrics port.
- Firewall blocks access from Prometheus.
- Agent process is stopped.

**Troubleshooting:**

On the standalone GPU server:

```bash
sudo systemctl status fleetintd

sudo ss -lntp | grep 15133
```

From the Prometheus server:

```bash
curl -v http://<gpu-server-ip>:15133/metrics
```

Verify that the agent listens on an address reachable from Prometheus and that network access to port `15133` is permitted.

### 3. Kubernetes Prometheus Target Is DOWN

**Possible causes:**

- Agent listening only on `127.0.0.1`.
- Incorrect metrics port annotation.
- Pod IP is not reachable from Prometheus.
- Agent pod is restarting or unhealthy.

**Troubleshooting:**

```bash
kubectl get pods -n fleet-intelligence -o wide

kubectl logs -n fleet-intelligence \
  -l app.kubernetes.io/name=fleet-intelligence-agent \
  --tail=100
```

Verify that the agent listens on port `15133` on an address reachable from Prometheus.

### 4. Metrics Endpoint Returns No GPU Metrics

**Possible causes:**

- DCGM HostEngine is unavailable.
- Incorrect DCGM connection configuration.
- Unsupported DCGM fields.
- GPU monitoring module initialization issues.

**Troubleshooting:**

For Kubernetes:

```bash
kubectl logs -n fleet-intelligence \
  -l app.kubernetes.io/name=fleet-intelligence-agent \
  --tail=200
```

For standalone deployments:

```bash
sudo journalctl -u fleetintd -n 200
```

Verify DCGM HostEngine connectivity and inspect the agent logs for unsupported fields or initialization errors.

### 5. Prometheus Target Is UP but Queries Return No Data

**Possible causes:**

- Incorrect metric names.
- Incorrect label selectors.
- Metric unavailable on the current hardware.
- Incorrect dashboard time range.

**Troubleshooting:**

Start with an unfiltered query:

```promql
dcgm_fi_dev_gpu_util
```

Inspect the live `/metrics` output to verify metric names and labels before adding filters.

### 6. Grafana Dashboard Panels Are Empty

**Possible causes:**

- Incorrect Prometheus data source.
- Dashboard imported with the wrong data source mapping.
- GPU variable filtering out available series.

**Troubleshooting:**

1. Open **Connections → Data Sources**.
2. Select Prometheus and click **Save & Test**.
3. Open Grafana Explore and execute the metric query directly.
4. Set the GPU variable to `All`.
5. Verify the dashboard time range.

### 7. GPU Utilization or Memory Shows Zero

A zero value can be expected when the GPU is idle.

Verify other metrics such as GPU temperature, power consumption, and total framebuffer memory.

If GPU metrics are missing entirely, investigate the scrape target and agent/DCGM connectivity.

### 8. GPU Profiling or ECC Metrics Are Missing

Some DCGM metrics depend on GPU model, driver version, DCGM version, and hardware support.

Verify the exact metric in the live exporter output before assuming that the dashboard or agent is malfunctioning.

### 9. GPU Power Values Look Unexpected

Compare:

```promql
dcgm_fi_dev_power_usage
```

```promql
dcgm_fi_dev_enforced_power_limit
```

Inspect the raw series, labels, and units. Check for duplicate series before aggregating values.

---

## Acceptance Criteria

- [x] Grafana dashboard JSON provided.
- [x] Prometheus Kubernetes scrape example uses Pod Discovery.
- [x] Individual Kubernetes agent pods are discovered using their pod IP and metrics port.
- [x] Prometheus target labels preserve pod, node, and namespace identity.
- [x] Helm `podAnnotations` support is used for Kubernetes scrape discovery.
- [x] Standalone deployment instructions are provided.
- [x] Standalone Prometheus scrape example uses static targets.
- [x] Both deployment methods use the `fleet-intelligence-agent` job name.
- [x] Dashboard queries use metric names and labels verified against exporter output.
- [x] Setup instructions documented.
- [x] Troubleshooting steps documented.
- [x] Relevant validation steps documented.
- [x] Prometheus alert rules included.

## Scope Notes

Alert notification delivery through external integrations such as Slack, Webex, or email is intentionally excluded.

This contribution focuses on metrics collection, GPU observability, visualization, Kubernetes per-agent Prometheus target discovery, standalone static target scraping, and Prometheus rule-based alert evaluation.