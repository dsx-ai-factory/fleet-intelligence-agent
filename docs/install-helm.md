# Helm Installation

## Prerequisites

- NVIDIA GPU Operator installed with standalone DCGM HostEngine enabled
  (`dcgm.enabled=true`). GPUCluster otherwise runs only the exporter's embedded
  HostEngine, which the agent cannot connect to.
- NVIDIA Datacenter Driver major version `510` or newer on the cluster nodes.
- DCGM HostEngine `4.2.3` or newer.
- A DCGM service endpoint reachable from the cluster. The chart automatically
  tries the ClusterPolicy service (`nvidia-dcgm`) and the DRA GPUCluster service
  (`nvidia-dcgm-dra`) in the `gpu-operator` namespace.
- Access to NGC container images (`nvcr.io`) and Helm charts (`helm.ngc.nvidia.com`) from your cluster/network.

Set shared variables once for the examples below:

```bash
# Namespace (override if needed)
NS=fleet-intelligence

CHART_VERSION='<version>'  # e.g. 0.3.2 or 0.3.2-rc.1

# Enrollment configuration - Go to the Fleet Intelligence UI to:
#   1. Generate an enrollment token (ENROLL_TOKEN)
#   2. Get the enrollment endpoint URL (ENROLL_ENDPOINT)
#      Note: Default is https://data.fleet-intelligence.nvidia.com
#            Check the 'Add New Node' page for your organization. 
ENROLL_ENDPOINT='<enroll-endpoint>'
ENROLL_TOKEN='<enroll-token>'
ENROLL_TOKEN_SECRET_NAME='fleet-intelligence-enroll-token'  # Recommended secret name
```

## Create namespace

```bash
kubectl create namespace "$NS" || true
```

## Create enrollment secret

If you need to enroll nodes, create the token Secret. The secret name should match the `ENROLL_TOKEN_SECRET_NAME` variable set above:

```bash
printf '%s' "$ENROLL_TOKEN" | kubectl create secret generic "$ENROLL_TOKEN_SECRET_NAME" \
  --namespace "$NS" \
  --from-file=token=/dev/stdin
```

## Install or upgrade

If your nodes do not use Fabric Manager, add
`--set fabricManagerLog.enabled=false` to the Helm command or set the value in
your values file. This omits the volume and its mount. By default, the
read-only mount uses a `FileOrCreate` host path, which can create the log file
if it is missing on the host.

When automatic enrollment is enabled, the chart also deploys an OpenTelemetry
gateway by default. It reuses `enroll.endpoint` and the enrollment token Secret
for gateway authentication; agents send metrics and logs through the gateway.
The gateway needs network access to the backend. Its in-cluster OTLP receiver is
unauthenticated, so use a CNI that enforces the chart's NetworkPolicy.

Set `otelGateway.enabled=false` to keep direct telemetry export. When enrollment
is disabled and the gateway is not explicitly enabled, direct export remains the
default. Existing saved values that explicitly set `otelGateway.enabled=false`
continue to opt out on upgrade. To enable the gateway for an existing deployment,
remove that saved override and supply the enrollment endpoint and token Secret,
or explicitly configure the gateway. Existing agent enrollment, inventory, and
attestation remain independent of the gateway.

If `env.FLEETINT_COLLECTOR_ENDPOINT` is set to a non-empty value, the agent
continues to use that endpoint even when the chart deploys its gateway. Remove
that override to route the agent through the chart-managed gateway.

The gateway has its own `otelGateway.tolerations`, which default to an empty list
independently of agent tolerations. Ensure at least one node can schedule the
gateway, or configure gateway tolerations for an appropriate node. Tolerations
permit scheduling on tainted nodes; they do not select system or CPU nodes.
The gateway also inherits the proxy
environment settings in `env`; the generated agent-to-gateway Service hostname
is appended to the agent's `NO_PROXY` so local telemetry bypasses the proxy.

The gateway reads its token from a mounted Secret file each time it enrolls.
For an externally managed Secret, Kubernetes projects updates asynchronously;
allow time for the new value to reach all gateway pods before revoking the old
token. No gateway restart is required. Existing JWTs can remain in use until
re-enrollment is needed, so a Secret update alone does not verify the new token.
For a chart-managed Secret, a Helm upgrade that changes the token rolls the pods.
Use the gateway image version associated with the chart: older images do not
support the file-based token configuration.

For an existing GHCR installation, keep the same release name and namespace.
Replace saved image repository or version overrides with the NGC references
for your selected release, while preserving enrollment settings and agent
state. New image and chart versions are published only to NGC.

Install:

```bash
helm install fleet-intelligence-agent fleet-intelligence-agent \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS" \
  --set enroll.enabled=true \
  --set enroll.endpoint="$ENROLL_ENDPOINT" \
  --set enroll.tokenSecretName="$ENROLL_TOKEN_SECRET_NAME"
```

Install (no enrollment):

```bash
helm install fleet-intelligence-agent fleet-intelligence-agent \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS"
```

Before upgrading, export your saved values to a private file:

```bash
umask 077
helm get values fleet-intelligence-agent --namespace "$NS" -o yaml > agent-values.yaml
```

Review `agent-values.yaml`: set `image.repository` to
`nvcr.io/nvidia/fleet-intelligence/agent` and `otelGateway.image.repository`
to `nvcr.io/nvidia/fleet-intelligence/otel-gateway` if overridden. Remove
`image.tag` and `otelGateway.image.tag` overrides to use the chart's version.
Keep your other saved settings.

Upgrade:

```bash
helm upgrade fleet-intelligence-agent fleet-intelligence-agent \
  --values agent-values.yaml \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS" \
  --set enroll.enabled=true \
  --set enroll.endpoint="$ENROLL_ENDPOINT" \
  --set enroll.tokenSecretName="$ENROLL_TOKEN_SECRET_NAME"
```

Optional: include node metadata during automatic enrollment:

```bash
helm upgrade fleet-intelligence-agent fleet-intelligence-agent \
  --values agent-values.yaml \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS" \
  --set enroll.enabled=true \
  --set enroll.endpoint="$ENROLL_ENDPOINT" \
  --set enroll.tokenSecretName="$ENROLL_TOKEN_SECRET_NAME" \
  --set-string enroll.nodeGroup="prod-a" \
  --set-string enroll.computeZone="us-east-1c"
```

Notes:
- Omit `enroll.nodeGroup` / `enroll.computeZone` keys to omit the flags and preserve existing stored values.
- Set either value to an empty string to clear it (for example: `--set-string enroll.nodeGroup=""`).

Upgrade (no enrollment):

```bash
helm upgrade fleet-intelligence-agent fleet-intelligence-agent \
  --values agent-values.yaml \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS"
```

Upgrade and explicitly remove persisted enrollment metadata:

```bash
helm upgrade fleet-intelligence-agent fleet-intelligence-agent \
  --values agent-values.yaml \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS" \
  --set enroll.enabled=false \
  --set enroll.unenroll=true
```

`enroll.enabled` and `enroll.unenroll` are mutually exclusive. Setting both to `true` causes Helm template rendering to fail.

To use a different image registry/repository, add:

```bash
--set image.repository="<custom-image-repo>"
```

The default endpoint list supports both GPU Operator workflows:

- `ClusterPolicy`: `nvidia-dcgm.gpu-operator.svc:5555`
- DRA `GPUCluster`: `nvidia-dcgm-dra.gpu-operator.svc:5555`

If DCGM is exposed at a different namespace, service name, or port, set the
explicit `env.DCGM_URL` override:

```bash
DCGM_URL='<dcgm-hostengine-address>'
--set env.DCGM_URL="$DCGM_URL"
```

## Custom labels and annotations

Add annotations and labels in your Helm values file without patching the chart:

```yaml
commonLabels:
  team: sre
serviceAccount:
  annotations:
    eks.amazonaws.com/role-arn: arn:aws:iam::123456789012:role/fleetint
podAnnotations:
  prometheus.io/scrape: true
  prometheus.io/port: 15133
```

`commonLabels` and `commonAnnotations` apply to resource metadata, not pods.
Use `podLabels` and `podAnnotations` for agent pods, or
`otelGateway.podLabels` and `otelGateway.podAnnotations` for gateway pods. See
the [chart values reference](../deployments/helm/fleet-intelligence-agent/README.md#custom-labels-and-annotations)
for precedence rules.

## Verifying deployment

After installation, verify the agent is running correctly:

```bash
# Check DaemonSet status
kubectl get daemonset fleet-intelligence-agent -n "$NS"

# Check pods (should be one per GPU node)
kubectl get pods -n "$NS" -l app.kubernetes.io/name=fleet-intelligence-agent

# View pod logs
kubectl logs -n "$NS" -l app.kubernetes.io/name=fleet-intelligence-agent --tail=50

# Watch rollout status
kubectl rollout status daemonset/fleet-intelligence-agent -n "$NS"
```

Check a specific pod in detail:

```bash
# Get a pod name
POD_NAME=$(kubectl get pods -n "$NS" -l app.kubernetes.io/name=fleet-intelligence-agent -o jsonpath='{.items[0].metadata.name}')

# Describe the pod
kubectl describe pod -n "$NS" "$POD_NAME"

# View full logs
kubectl logs -n "$NS" "$POD_NAME" --follow
```

## Fault injection for testing

Fault injection is disabled by default. To enable it on an existing release:

```bash
helm upgrade fleet-intelligence-agent fleet-intelligence-agent \
  --values agent-values.yaml \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS" \
  --reuse-values \
  --set enableFaultInjection=true

kubectl rollout status daemonset/fleet-intelligence-agent -n "$NS"
```

Enabling the endpoint does not inject faults automatically. Access remains
localhost-only. Set `POD_NAME` to the target agent pod after the rollout, then run:

```bash
kubectl exec -n "$NS" "$POD_NAME" -c fleet-intelligence-agent -- \
  fleetint inject \
  --server-url=http://127.0.0.1:15133 \
  --component=cpu \
  --fault-type=component-error \
  --fault-message="Helm fault injection test"

# Clear the injected component fault after testing.
kubectl exec -n "$NS" "$POD_NAME" -c fleet-intelligence-agent -- \
  fleetint inject \
  --server-url=http://127.0.0.1:15133 \
  --component=cpu \
  --clear
```

Use a local `--server-url` matching your `listenAddress` and an enabled component.
The example uses the chart's default listener, `127.0.0.1:15133`.

To disable the endpoint, repeat the Helm upgrade with
`--set enableFaultInjection=false`; `--reuse-values` preserves the setting if omitted.

## Troubleshooting

**Pods not starting:**

```bash
# Check pod events
kubectl describe pod -n "$NS" -l app.kubernetes.io/name=fleet-intelligence-agent
```

Common issues:
- **ImagePullBackOff**: Verify nodes can reach `nvcr.io` and the image tag exists
- **Pending**: Check the node has either `nvidia.com/gpu.deploy.dcgm=true` or
  `nvidia.com/gpu.deploy.dcgm-dra=true`
- **CrashLoopBackOff**: Check logs for errors

**Enrollment failures:**

```bash
# Check init container logs
kubectl logs -n "$NS" "$POD_NAME" -c enroll

# Verify enrollment secret exists
kubectl get secret "$ENROLL_TOKEN_SECRET_NAME" -n "$NS"

# Check secret content (verify token is not empty)
kubectl get secret "$ENROLL_TOKEN_SECRET_NAME" -n "$NS" -o jsonpath='{.data.token}' | base64 -d | wc -c
```

**DCGM connection issues:**

```bash
# Verify the ClusterPolicy or GPUCluster DCGM service is present
kubectl get svc -n gpu-operator \
  -l 'app in (nvidia-dcgm,nvidia-dcgm-dra)'

# Test the ClusterPolicy endpoint from a pod; use nvidia-dcgm-dra for GPUCluster
kubectl exec -n "$NS" "$POD_NAME" -- curl -v telnet://nvidia-dcgm.gpu-operator.svc:5555

# Check DCGM endpoint environment variables
kubectl get pods -n "$NS" "$POD_NAME" -o jsonpath='{.spec.containers[0].env}'
```

If DCGM is at a different location, update the URL:

```bash
helm upgrade fleet-intelligence-agent fleet-intelligence-agent \
  --values agent-values.yaml \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS" \
  --reuse-values \
  --set env.DCGM_URL="<dcgm-service>:<port>"
```

## Node Scheduling

**By default**, the agent deploys to nodes where either GPU Operator workflow
runs standalone DCGM. The two node affinity terms are alternatives:

```yaml
nodeSelectorTerms:
  - matchExpressions:
      - key: nvidia.com/gpu.deploy.dcgm
        operator: In
        values: ["true"]
  - matchExpressions:
      - key: nvidia.com/gpu.deploy.dcgm-dra
        operator: In
        values: ["true"]
```

The agent requires a DCGM HostEngine to collect GPU metrics, so it must
co-locate with DCGM. GPU Operator applies the appropriate label when standalone
DCGM is enabled.

If you need custom scheduling, replace `affinity` or set `nodeSelector`. A
non-empty `nodeSelector` takes precedence over `affinity`. You can also
configure tolerations for GPU taints.
The examples below use a generic label to illustrate the override syntax — replace it with the actual label used in your cluster.

Using `--set` (quote the tolerations for zsh, and escape dots in the label key):

```bash
helm upgrade --install fleet-intelligence-agent fleet-intelligence-agent \
  --repo https://helm.ngc.nvidia.com/nvidia/fleet-intelligence \
  --version "$CHART_VERSION" \
  --namespace "$NS" \
  --set-string nodeSelector.my-org\\.com/gpu-node=true \
  --set 'tolerations[0].key=nvidia.com/gpu' \
  --set 'tolerations[0].operator=Exists' \
  --set 'tolerations[0].effect=NoSchedule'
```

Using a values file:

```yaml
nodeSelector:
  my-org.com/gpu-node: "true"

tolerations:
  - key: "nvidia.com/gpu"
    operator: "Exists"
    effect: "NoSchedule"
```
