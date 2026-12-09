This example demonstrates end-to-end GPU observability using the agent's Prometheus metrics endpoint.

## What's Included

### 1. Grafana Dashboard

Organized into dedicated sections:

- **Fleet Overview:** GPU utilization, temperature, power, and memory.
- **GPU Performance:** Utilization, power consumption, temperature, and clock frequencies.
- **GPU Memory & Capacity:** Framebuffer memory used, free, total, and utilization.
- **GPU Reliability & Profiling:** ECC errors, PCIe replay counters, SM activity, and DRAM activity.
- **Host Infrastructure:** CPU, memory, disk, and network monitoring.

### 2. Prometheus Integration

- Prometheus scrape configuration for the Fleet Intelligence Agent.
- Uses the `/metrics` endpoint on port `15133`.
- Kubernetes Service example for in-cluster discovery.
- 30-second scrape interval.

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
- Installation and configuration steps.
- Grafana dashboard import instructions.
- PromQL validation examples.
- Troubleshooting guide.

---

## Architecture

```text
                 NVIDIA GPU
                     |
                     v
              DCGM HostEngine
                  :5555
                     |
                     v
          Fleet Intelligence Agent
                     |
               /metrics :15133
                     |
                     v
                Prometheus
                  /     \
                 v       v
              Grafana  Alert Rules
              Dashboard
```

**Port distinction:**
- `5555`: DCGM HostEngine connection used by the agent.
- `15133`: Fleet Intelligence Agent Prometheus metrics endpoint.

---

## Setup Instructions

### Prerequisites

- Kubernetes cluster with NVIDIA Fleet Intelligence Agent deployed.
- Prometheus installed in the cluster.
- Grafana installed and connected to Prometheus.
- Agent metrics endpoint reachable from Prometheus.

### Step 1: Expose the Agent Metrics Service

Create a Kubernetes Service:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: fleet-intelligence-agent-metrics
  namespace: fleet-intelligence
spec:
  type: ClusterIP
  selector:
    app.kubernetes.io/instance: fleet-intelligence-agent
    app.kubernetes.io/name: fleet-intelligence-agent
  ports:
    - name: metrics
      port: 15133
      targetPort: 15133
      protocol: TCP
```

Apply the configuration:

```bash
kubectl apply -f fleet-agent-service.yaml
```

Verify the Service:

```bash
kubectl get svc -n fleet-intelligence
kubectl get endpoints -n fleet-intelligence
```

### Step 2: Configure Prometheus Scraping

Add the following scrape configuration:

```yaml
- job_name: fleet-intelligence-agent
  scrape_interval: 30s
  metrics_path: /metrics
  static_configs:
    - targets:
        - fleet-intelligence-agent-metrics.fleet-intelligence.svc.cluster.local:15133
```

Apply the configuration using the appropriate Prometheus deployment or Helm configuration mechanism.

### Step 3: Validate Prometheus Target

Navigate to:

`http://<prometheus-address>:9090/targets`

Verify that:

- Job: `fleet-intelligence-agent`
- Endpoint: Agent Service on port `15133`
- Health: `UP`

### Step 4: Import Grafana Dashboard

1. Open Grafana.
2. Navigate to **Dashboards → New → Import**.
3. Upload `fleet-intelligence-gpu-dashboard.json`.
4. Select the configured Prometheus data source.
5. Import the dashboard.
6. Select the GPU variable to filter GPU-specific metrics.

### Step 5: Configure Prometheus Alert Rules

Load the provided `fleet-intelligence-alerts.yml` through the supported Prometheus rule configuration mechanism.

Verify loaded rules at:

`http://<prometheus-address>:9090/rules`

External notification delivery is outside the scope of this example.

---

## Validation

### Verify Agent Metrics

```bash
kubectl run metrics-test \
  -n fleet-intelligence \
  --image=curlimages/curl:8.12.1 \
  --restart=Never \
  --command -- sh -c \
  'curl -fsS http://fleet-intelligence-agent-metrics:15133/metrics'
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

### Validation Checklist

- [ ] Agent pod is running.
- [ ] Metrics endpoint returns Prometheus exposition data.
- [ ] Kubernetes Service has valid endpoints.
- [ ] Prometheus target reports `UP`.
- [ ] GPU metrics return expected series.
- [ ] Grafana data source connectivity succeeds.
- [ ] Dashboard imports successfully.
- [ ] Dashboard panels display available metrics.
- [ ] Prometheus alert rules load successfully.

---

## Troubleshooting

### 1. Prometheus Target Is DOWN

**Possible causes:**
- Incorrect Service selector.
- Agent listening only on `127.0.0.1`.
- Incorrect target port.
- Network connectivity or DNS issues.

**Troubleshooting:**

```bash
kubectl get pods -n fleet-intelligence -o wide

kubectl get svc -n fleet-intelligence

kubectl get endpoints -n fleet-intelligence

kubectl logs -n fleet-intelligence \
  -l app.kubernetes.io/name=fleet-intelligence-agent \
  --tail=100
```

Verify that the agent listens on `0.0.0.0:15133` and that the Service forwards traffic to port `15133`.

### 2. Metrics Endpoint Returns No GPU Metrics

**Possible causes:**
- DCGM HostEngine is unavailable.
- Incorrect DCGM connection configuration.
- Unsupported DCGM fields.
- GPU monitoring module initialization issues.

**Troubleshooting:**

```bash
kubectl logs -n fleet-intelligence \
  -l app.kubernetes.io/name=fleet-intelligence-agent \
  --tail=200
```

Verify DCGM HostEngine connectivity and inspect the agent logs for unsupported fields or initialization errors.

### 3. Prometheus Target Is UP but Queries Return No Data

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

### 4. Grafana Dashboard Panels Are Empty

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

### 5. GPU Utilization or Memory Shows Zero

A zero value can be expected when the GPU is idle.

Verify other metrics such as GPU temperature, power consumption, and total framebuffer memory.

If GPU metrics are missing entirely, investigate the scrape target and agent/DCGM connectivity.

### 6. GPU Profiling or ECC Metrics Are Missing

Some DCGM metrics depend on GPU model, driver version, DCGM version, and hardware support.

Verify the exact metric in the live exporter output before assuming that the dashboard or agent is malfunctioning.

### 7. GPU Power Values Look Unexpected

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
- [x] Prometheus scrape example uses the documented metrics endpoint and port.
- [x] Dashboard queries use metric names and labels verified against exporter output.
- [x] Setup instructions documented.
- [x] Troubleshooting steps documented.
- [x] Relevant validation steps documented.
- [x] Prometheus alert rules included.

<img width="1650" height="772" alt="Screenshot 2026-12-06 at 11 39 06 AM" src="https://github.com/user-attachments/assets/540cd0af-3b8b-4908-a15f-269d3718075f" />
<img width="1668" height="842" alt="Screenshot 2026-12-06 at 11 39 46 AM" src="https://github.com/user-attachments/assets/e2875ac4-9db7-406a-9390-18b3ae29a012" />
<img width="1670" height="917" alt="Screenshot 2026-12-06 at 11 48 23 AM" src="https://github.com/user-attachments/assets/a4a8222e-61b5-4e11-9291-a83efbd17fcd" />
<img width="1664" height="759" alt="Screenshot 2026-12-06 at 11 48 35 AM" src="https://github.com/user-attachments/assets/21074792-6e2d-4f6b-b63a-90564a460bff" />
<img width="1913" height="938" alt="Screenshot 2026-12-06 at 11 49 09 AM" src="https://github.com/user-attachments/assets/3201d079-49ef-40ed-8417-f7a33f8619b7" />
<img width="625" height="396" alt="Screenshot 2026-12-06 at 11 49 34 AM" src="https://github.com/user-attachments/assets/624fef40-7871-4bb4-9ff5-c16da83b66bc" />
<img width="1118" height="772" alt="Screenshot 2026-12-06 at 11 34 15 AM" src="https://github.com/user-attachments/assets/a3ea6f06-4a41-41a2-8467-5015e2017ef5" />



## Scope Notes

Alert notification delivery through external integrations such as Slack, Webex, or email is intentionally excluded.

This contribution focuses on metrics collection, GPU observability, visualization, and Prometheus rule-based alert evaluation.
