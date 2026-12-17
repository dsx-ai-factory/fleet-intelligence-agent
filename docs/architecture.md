# Architecture

This document explains how the Fleet Intelligence Agent works at runtime on bare metal and Kubernetes.

## Agent runtime model

At runtime, the agent follows a consistent pipeline:

1. Discover available components (GPU/DCGM and system-level checks).
2. Collect telemetry and health signals.
3. Evaluate component health and status.
4. Publish results through:
   - HTTP API
   - Prometheus metrics endpoint (`/metrics`)
   - Optional remote export
   - Optional local file export

## Bare metal runtime architecture

On bare metal, the agent runs directly on the host and talks to local NVIDIA stack dependencies.

### Dependency graph

```mermaid
flowchart LR
  GPU["NVIDIA GPUs"] --> DRV["NVIDIA Driver"] --> NVML["NVML"]
  NVML --> DCGM["DCGM HostEngine"]
  DCGM --> AGENT["fleetint agent process"]

  AGENT --> COMP["Component checks + health evaluation"]
  COMP --> API["HTTP API + /metrics"]
  COMP --> EXPORT["Export pipeline"]
```

### Runtime behavior

- GPU/DCGM components read health and telemetry from DCGM/NVML-backed data paths.
- DCGM collection separates native sampling from cached reads. Each collection
  path uses at most two sampling groups so slower fields do not slow other fields.
  See [DCGM sampling intervals](configuration.md#dcgm-sampling-intervals).
- CPU and profiling collectors defer native setup until DCGM is available and
  retry incomplete setup. Session replacement resets their native resources.
- System components read host state (CPU, memory, disk, network, OS/kernel/library/PCI views).
- The agent evaluates component health continuously and serves current state via API/metrics.
- Exporters serialize telemetry/events/health data for downstream ingestion.

## Kubernetes runtime architecture

In Kubernetes, the same agent runtime executes inside a pod (typically one pod per GPU node).

### Dependency graph

```mermaid
flowchart LR
  subgraph CL["Kubernetes cluster"]
    subgraph NODE["GPU node"]
      GPU["NVIDIA GPUs"] --> DRV["NVIDIA Driver"] --> NVML["NVML"]

      subgraph GOP["GPU platform services"]
        DCGM["DCGM HostEngine"]
        SVC["DCGM Service endpoint"]
      end

      subgraph POD["fleet-intelligence-agent pod"]
        AGENT["fleetint runtime"]
        COMP["Component checks + health evaluation"]
        API["HTTP API + /metrics"]
      end
    end
  end

  DCGM --> SVC --> AGENT
  AGENT --> COMP --> API
```

### Runtime behavior

- Agent component logic is the same as bare metal.
- DCGM-backed components consume DCGM over the cluster endpoint (`DCGM_URL`).
- The pod reads required host-level views through mounted paths and runtime-provided device access.
- Health evaluation and export behavior remain identical to host mode.

## Data flow inside the agent

### Identity

The in-band source is identified by its persisted `agentUUID`. It is initialized
from a valid SMBIOS/DMI system UUID or a generated fallback and then reused.
`systemUUID` reports only hardware identity, with no fallback. The backend's
canonical `nodeUUID` identifies the node that this source is associated with.

The local metadata command exposes `agent_uuid` and its deprecated `machine_id`
alias from one stored value. Inventory and attestation requests continue using
that source UUID. Backend acknowledgements expose `agentUUID`; their deprecated
`nodeUUID` field echoes the same source UUID. The deprecated inventory `machineId`
field contains the OS machine ID and is not matching evidence.

```mermaid
flowchart TD
  INPUT["GPU + DCGM + System signals"] --> COLLECT["Collectors"]
  COLLECT --> STATE["Component state model"]
  STATE --> HEALTH["Health evaluation"]
  HEALTH --> API["HTTP/metrics output"]
  HEALTH --> EXPORT["Exporters (remote/file)"]
```

## Dependency and failure behavior

- If DCGM is unavailable, DCGM-backed GPU components degrade while non-DCGM components can continue.
- If GPU runtime/device access is unavailable in Kubernetes, GPU-facing checks may fail or report degraded state.
- If upstream signals recover, component health transitions back based on normal collection/evaluation cycles.

## Backend authentication and JWT recovery

Inventory, nonce, and attestation requests save a refreshed JWT when a successful
backend response includes the `jwt_assertion` header. Each workflow can refresh
credentials independently of telemetry uploads. A late response using an older
JWT does not replace a token already updated by another backend workflow.
Before a request, the agent uses the current JWT from shared state. If the backend
returns HTTP `401`, the agent obtains a new JWT from `/v1/agent/enroll` using its
stored service key, persists it, and retries the request once. Other HTTP errors,
including `403`, do not trigger re-enrollment. The existing nonce response's
`jwtAssertion` JSON field uses the same shared refresh handler as response
headers. Once a header or another request has updated the stored JWT, an older
nonce-body token cannot replace it. The attestation manager receives only the
nonce and its timestamp; JWT persistence belongs to shared authentication handling.
Inventory, nonce, and attestation use one authentication wrapper that installs
refresh handling and performs 401 recovery for both the initial request and replay.

Direct telemetry export handles refresh headers and re-enrollment for both
metrics and logs, including uploads that contain only logs. A JWT obtained while
sending metrics is used immediately for logs in the same export. A token obtained
by re-enrollment is retained even if the retried upload fails. Telemetry saves a
returned JWT once after the send completes. Replacing an existing token uses an
atomic conditional write against the JWT that started the export, preserving
an intervening API refresh and synchronizing the in-memory token with shared state.

When telemetry uses the OTel gateway, the gateway owns its backend JWT; agents do
not send their JWTs to it. Metrics and logs share the gateway's authentication
extension. Both signals consume refresh headers on successful initial and retried
responses, and can re-enroll and replay a rejected request once. Concurrent
rejections share recovered credentials, and failed responses do not replace the
JWT. Gateway service-key rotation follows the mounted Secret behavior described
in [Helm installation](install-helm.md).
