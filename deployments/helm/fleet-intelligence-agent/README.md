# fleet-intelligence-agent Helm chart

This chart deploys the `fleet-intelligence-agent` DaemonSet.

## Install

For installation steps (NGC chart, enrollment, and
`helm install`/`helm upgrade`), see `docs/install-helm.md`.

The chart is published as `fleet-intelligence-agent` at `https://helm.ngc.nvidia.com/nvidia/fleet-intelligence`.

## Configuration

Common values (defaults from `values.yaml`):

| Value | Default | Description |
| --- | --- | --- |
| `image.repository` | `nvcr.io/nvidia/fleet-intelligence/agent` | Agent image repository. |
| `image.tag` | `""` | Image tag (empty uses chart `appVersion`). |
| `image.pullPolicy` | `IfNotPresent` | Image pull policy. |
| `imagePullSecrets` | `[]` | Optional image pull secrets (set when pulling from private registries). |
| `commonLabels` | `{}` | Labels added to every resource (not pods). |
| `commonAnnotations` | `{}` | Annotations added to every resource (not pods). |
| `podLabels` | `{}` | Agent pod labels. |
| `podAnnotations` | `{}` | Agent pod annotations. |
| `daemonset.annotations` | `{}` | DaemonSet annotations. |
| `daemonset.updateStrategy` | `{}` | DaemonSet update strategy. Empty uses the Kubernetes default (`RollingUpdate`, `maxUnavailable: 1`). |
| `hostPID` | `true` | Use host PID namespace. |
| `runtimeClassName` | `nvidia` | RuntimeClass for NVIDIA runtime. |
| `podSecurityContext` | `{}` | Optional DaemonSet pod security context. |
| `securityContext.privileged` | `true` | Run privileged. |
| `securityContext.runAsUser` | `0` | Run as root. |
| `securityContext.runAsGroup` | `0` | Run as root group. |
| `env.DCGM_URL` | `""` | Explicit DCGM HostEngine endpoint; takes precedence over `DCGM_URLS`. |
| `env.DCGM_URLS` | `nvidia-dcgm.gpu-operator.svc:5555,nvidia-dcgm-dra.gpu-operator.svc:5555` | Ordered TCP endpoints tried when `DCGM_URL` is unset. |
| `env.DCGM_URL_IS_UNIX_SOCKET` | `"false"` | Treat `DCGM_URL` as a unix socket path. |
| `env.MALLOC_ARENA_MAX` | `4` | glibc arena cap to help constrain RSS for DCGM/cgo-heavy workloads. |
| `env.FLEETINT_COLLECT_INTERVAL` | `"1m"` | Data export interval (1s to 24h). |
| `env.FLEETINT_INCLUDE_METRICS` | `"true"` | Include metrics in export. |
| `env.FLEETINT_INCLUDE_EVENTS` | `"true"` | Include events in export. |
| `env.FLEETINT_INCLUDE_MACHINEINFO` | `"true"` | Include machine info in export. |
| `env.FLEETINT_INCLUDE_HEALTHCHECKS` | `"true"` | Include component health data in export. |
| `env.FLEETINT_METRICS_LOOKBACK` | `"1m"` | Lookback window for metrics export. |
| `env.FLEETINT_EVENTS_LOOKBACK` | `"1m"` | Lookback window for events export. |
| `env.FLEETINT_CHECK_INTERVAL` | `"30s"` | Standard interval for component checks, metric scrapes, and standard DCGM sampling (1s to 24h). |
| `env.FLEETINT_DCGM_EXTENDED_INTERVAL` | `"60s"` (agent default) | Extended DCGM sampling interval. A longer standard interval still applies; cached reads use the standard interval. |
| `env.FLEETINT_DCGM_FIELD_PROFILES` | unset | Field-to-profile assignments, such as `1110=extended`. Omitted fields keep built-in assignments. See [configuration](../../../docs/configuration.md#dcgm-sampling-intervals). |
| `env.FLEETINT_DCGM_HEALTH_CHECK_INTERVAL` | `"1m"` | DCGM passive-health polling frequency (1m to 24h). |
| `env.FLEETINT_RETRY_MAX_ATTEMPTS` | `"3"` | Max retry attempts for failed exports. |
| `env.FLEETINT_INVENTORY_ENABLED` | `"true"` | Enable or disable the inventory loop. |
| `env.FLEETINT_INVENTORY_INTERVAL` | `"1h"` | Inventory loop interval override. Minimum: `5m`. |
| `env.FLEETINT_ATTESTATION_ENABLED` | `"true"` | Enable or disable the attestation loop. |
| `env.FLEETINT_ATTESTATION_INTERVAL` | `"24h"` | Attestation interval override. Minimum: `5m`. |
| `env.HTTP_PROXY` | `""` | Optional HTTP proxy for outbound requests. |
| `env.HTTPS_PROXY` | `""` | Optional HTTPS proxy for outbound requests. |
| `env.NO_PROXY` | unset | Hosts that bypass the proxy; the chart appends its gateway Service hostname when using the automatic gateway endpoint. |
| `logLevel` | `warn` | Log level. |
| `listenAddress` | `127.0.0.1:15133` | Listen address. |
| `retentionPeriod` | `24h` | Retention period for stored metrics and events. |
| `components` | `all` | Enabled components. |
| `enableFaultInjection` | `false` | Enable the localhost-only fault injection endpoint for testing; does not inject faults automatically. |
| `fabricManagerLog.enabled` | `true` | Mount the host Fabric Manager log. Set to `false` to omit the mount and avoid creating a missing host log file. |
| `workloadAttribution.source` | unset | Workload assignment source. Currently supported value: `hpc`. Leaving it unset disables workload attribution. |
| `workloadAttribution.hpc.jobMappingDir` | `""` | Host mapping directory mounted read-only when the source is `hpc`; an explicit absolute path is required. |
| `workloadAttribution.hpc.gpuIdentifier` | `dcgm_index` | Mapping filename identifier: `dcgm_index` or `uuid`. |
| `enroll.enabled` | `false` | Enable enrollment init container. |
| `enroll.unenroll` | `false` | Run explicit unenroll init container (cleanup persisted enrollment metadata). |
| `enroll.force` | `false` | Append `--force` to the enrollment command. |
| `enroll.endpoint` | `""` | Enrollment endpoint. (Default: https://data.fleet-intelligence.nvidia.com) |
| `enroll.tokenSecretName` | `""` | Secret name for enrollment token. |
| `enroll.tokenSecretKey` | `token` | Secret key for enrollment token. |
| `enroll.tokenValue` | `""` | Inline token value (optional). |
| `enroll.nodeGroup` | `(not set)` | Optional `--node-group` enroll flag. Omit key to omit flag, set `""` to clear stored value. |
| `enroll.computeZone` | `(not set)` | Optional `--compute-zone` enroll flag. Omit key to omit flag, set `""` to clear stored value. |
| `enroll.securityContext` | (inherits) | Full container security context override for enrollment. |
| `enroll.unenrollSecurityContext` | (inherits) | Full container security context override for unenrollment. |
| `ports.http` | `15133` | HTTP port. |
| `resources.requests.cpu` | `100m` | CPU request. |
| `resources.requests.memory` | `256Mi` | Memory request. |
| `resources.requests.ephemeral-storage` | `256Mi` | Ephemeral storage request. |
| `resources.limits.cpu` | `500m` | CPU limit. |
| `resources.limits.memory` | `512Mi` | Memory limit. |
| `resources.limits.ephemeral-storage` | `1Gi` | Ephemeral storage limit. |
| `nodeSelector` | `{}` | Optional custom node selector. When set, it takes precedence over `affinity`. |
| `tolerations` | `[]` | Tolerations. |
| `affinity` | DCGM `ClusterPolicy` or `GPUCluster` node affinity | Affinity rules. The default accepts either GPU Operator DCGM node label. |
| `serviceAccount.create` | `true` | Create ServiceAccount. |
| `serviceAccount.name` | `""` | ServiceAccount name. |
| `serviceAccount.automountToken` | `false` | Automount service account token. |
| `serviceAccount.annotations` | `{}` | ServiceAccount annotations, e.g. for workload identity. |
| `otelGateway.resources.requests.memory` | `256Mi` | Memory request per gateway pod. |
| `otelGateway.resources.limits.memory` | `1Gi` | Memory limit per gateway pod. |
| `otelGateway.annotations` | `{}` | Gateway Deployment annotations. |
| `otelGateway.tolerations` | (inherits `tolerations`) | Gateway pod tolerations; set an explicit list to override the agent's tolerations. |
| `otelGateway.podLabels` | `{}` | Gateway pod labels. |
| `otelGateway.podAnnotations` | `{}` | Gateway pod annotations. |
| `otelGateway.service.annotations` | `{}` | Gateway Service annotations. |

The gateway uses HTTP/1.1 for backend telemetry so concurrent requests can use separate TCP connections. Metrics and logs each have 16 workers and a 192 MiB in-memory queue per gateway pod. The two queues can hold up to 384 MiB of serialized payloads combined. When a queue fills, the gateway drops new batches for that signal. The queue budget excludes in-flight requests and other process memory.

The telemetry gateway trims leading and trailing whitespace from its enrollment token before authentication and rejects whitespace-only values. Characters inside the token are preserved.

### Custom labels and annotations

```yaml
commonLabels:
  team: sre
podAnnotations:
  prometheus.io/scrape: true
```

`commonLabels` and `commonAnnotations` apply to every resource's metadata but
not to pod templates; use `podLabels`, `podAnnotations`, and their
`otelGateway` equivalents for pods. Resource-specific annotations take
precedence over `commonAnnotations`; set a key to `null` to drop it. Labels the
chart sets itself and the gateway's `checksum/config` and `checksum/sak-secret`
annotations cannot be overridden. Values are rendered as strings.

The gateway's checksum annotations hash the whole ConfigMap and Secret, so
changing `commonLabels` or `commonAnnotations` restarts the gateway pods.

### Fault injection for testing

Set `enableFaultInjection: true` to add `--enable-fault-injection` to the agent
arguments. When false or omitted, fault injection remains disabled.
See [Fault injection for testing](../../../docs/install-helm.md#fault-injection-for-testing)
for enabling the option and injecting or clearing a fault from inside an agent pod.

### Slurm workload identity

Enable workload identity to send GPU-to-job relationships with the agent's
normal telemetry:

```yaml
workloadAttribution:
  source: hpc
  hpc:
    jobMappingDir: /var/run/nvidia/slurm
    gpuIdentifier: uuid
```

The chart mounts the host mapping directory read-only. Slurm Prolog/Epilog
hooks must maintain the files. Use `dcgm_index` instead of `uuid` only when the
numeric filenames match the DCGM `gpu` label, as they do for the dcgm-exporter
convention.

See [Send Slurm workload identity to Fleet Intelligence](../../../docs/configuration.md#send-slurm-workload-identity-to-fleet-intelligence)
for mapping-file requirements and verification steps.

### Enrollment (per node via init container)

`enroll.enabled` and `enroll.unenroll` are mutually exclusive; do not set both to `true`.
Set `enroll.force=true` to append `--force` to `fleetint enroll`.
Set `enroll.nodeGroup` / `enroll.computeZone` to pass optional enrollment metadata via the init container command.

See `docs/install-helm.md` for the enrollment flow and secret creation steps.

### DaemonSet security context overrides

The top-level `securityContext` applies to the agent and, by default, to the
enrollment and unenrollment init containers. Set it to `null` to omit it
for the agent and any inheriting init container.

Omit `enroll.securityContext` or `enroll.unenrollSecurityContext` to inherit
the top-level context. A nonempty map replaces it in full. Set either override
to `null` or `{}` to omit the context for that init container. The existing
`enroll.unenroll` boolean still controls whether the unenrollment init
container runs.

For example, this override runs the enrollment init container as a non-root
UID while retaining the default context for the agent. The runtime image has
no built-in non-root user, so the override must set an explicit UID/GID, and
`/var/lib/fleetint` (mounted as a `hostPath`, created by kubelet as root on
first use) must be writable by that UID/GID before this container starts —
for example by pre-creating the directory on the host and `chown`-ing it.

```yaml
enroll:
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    allowPrivilegeEscalation: false
    capabilities:
      drop: [ALL]
```

Validate the permissions needed for GPU and host access, including access to
existing enrollment state, before deploying a custom context.

## Notes

- The chart assumes standalone DCGM HostEngine is enabled in NVIDIA GPU Operator
  with `dcgm.enabled=true`. The default endpoint list supports both the
  `ClusterPolicy` and DRA `GPUCluster` workflows. Set `env.DCGM_URL` to use a
  custom endpoint.
- The DaemonSet uses `runtimeClassName: nvidia` by default.
- **Node Scheduling**: The default node affinity accepts either
  `nvidia.com/gpu.deploy.dcgm=true` (`ClusterPolicy`) or
  `nvidia.com/gpu.deploy.dcgm-dra=true` (`GPUCluster`). Set `affinity` to
  customize this rule, or set `nodeSelector` to use a custom selector instead.

## OpenShift privileged SCC

The chart does not grant the agent service account access to OpenShift's
`privileged` SCC; bind it yourself if your cluster requires it. The agent's
service account name is `serviceAccount.name` if set, otherwise the release
fullname (`helm template ... | grep serviceAccountName` shows the rendered
value). Grant access with:

```bash
oc adm policy add-scc-to-user privileged \
  -z <service-account-name> -n <release-namespace>
```

or equivalently, apply a RoleBinding:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: <release-name>-privileged-scc
  namespace: <release-namespace>
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: system:openshift:scc:privileged
subjects:
  - kind: ServiceAccount
    name: <service-account-name>
    namespace: <release-namespace>
```

Use a dedicated service account (not `default`) so the privileged grant is
scoped to the agent.
