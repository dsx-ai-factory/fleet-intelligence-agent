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

Prometheus Alert Rules

Includes rules for:

- GPU temperature thresholds.
- GPU memory pressure.
- GPU power consumption relative to enforced power limits.
- Double-bit ECC errors.
- PCIe replay counter increases.
- Fleet Intelligence Agent availability.