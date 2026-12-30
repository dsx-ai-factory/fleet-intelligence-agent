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

- If DCGM is unavailable on a GPU host, DCGM-backed components report `Degraded`
  while non-DCGM components continue. Health exports retain the native failure
  message and stable DCGM status details in the existing error and extra-info fields.
- The component registry applies the same connection-health policy to daemon
  reporting and one-time scans. Once connected, health checks retain their
  existing startup and missing-data behavior; there is no additional requirement
  to wait for usable samples before reporting health.
- Invalid DCGM sessions recover inside the agent. One background worker retires
  the failed session, waits for its in-flight native calls to finish, and
  reconnects to an existing host engine. FI does not start the host engine or
  restart its own process as part of this recovery.
- Reconnect attempts have a 30-second cooldown after each attempt finishes,
  including successful attempts. Failed sessions are invalidated and retired
  before waiting for that deadline; collector error notifications cannot
  bypass the cooldown.
- Managed DCGM shutdown rejects new operations immediately and waits up to
  10 seconds for the recovery worker's native cleanup. If that wait expires,
  it returns a timeout error; the daemon logs a warning and continues shutdown.
  Native teardown is never forced while calls remain active.
- Field, health, CPU, and profiling collectors discard retired results and
  recreate their groups and watches for the new session.
- DCGM metric vectors, including absolute counters, are reset when a session
  retires and before a replacement session is published. Components keep their
  existing polling loops and repopulate metrics through normal checks. This is
  best-effort cleanup: an in-flight check can write after a reset, and a scrape
  already in progress can still include old samples. A late series can persist
  until another reset or, for a label set still collected, the next update.
- A native call that never returns can delay safe reconnection. The agent keeps
  serving its other functions; it does not unload the native library underneath
  an active call or start overlapping retries. Recovery starts after an operation
  reports a session error. A lone native call that hangs without returning an
  error has no independent per-call watchdog.
- If GPU runtime/device access is unavailable in Kubernetes, GPU-facing checks may fail or report degraded state.
- If upstream signals recover, component health transitions back based on normal collection/evaluation cycles.

## Backend authentication and JWT recovery

Inventory, nonce, attestation, and direct telemetry share one thread-safe
authentication manager. SQLite stores the service access key (SAK), JWT, backend
endpoint, enrollment revision, and node identity. Both the SAK and JWT require
state-file protections.

On first use after startup, the manager reuses the persisted JWT. If none exists,
it exchanges the SAK at `/v1/agent/enroll` for a JWT. Successful responses can
refresh that JWT through the `jwt_assertion` header or the nonce response's
`jwtAssertion` JSON field. Headers take precedence when both are present.
Refreshes are accepted only if the session still contains the JWT used by that
request, so a late response cannot replace another accepted refresh. Accepted
JWTs are saved under the existing SQLite `token` metadata key. A persistence
failure is logged; the token remains usable in memory.

On HTTP `401`, the manager reuses a concurrently refreshed token or exchanges
the SAK and retries once. Concurrent acquisition and recovery share the same
exchange, including its error. Existing waiters receive that result; a later
independent call may retry. Each caller may cancel its own wait, and the exchange
is canceled when no callers remain. A 401 replay stays within the original
enrollment; if enrollment changes, the workflow returns an error so a later run
can rebuild its payload. Other HTTP errors, including `403`, do not trigger re-enrollment.
The recovered JWT is saved before replay, so it survives a failed replay.
Metrics and logs use the same manager, so a refresh from one signal is available
to the next signal and to API workflows immediately.

An endpoint, SAK, or enrollment revision change starts a new session; unenrollment
clears the active session. Old in-flight responses update only their old session.
Metadata edits that change the effective enrollment atomically delete the saved
JWT and advance its revision; unchanged enrollment settings preserve the JWT.
The revision includes a fresh managed identifier, separate from the editable
`enrolled_at` timestamp, so restoring an earlier timestamp cannot revive an old
session. Legacy state uses its timestamp until the next enrollment change.
The enrollment CLI atomically saves its initial JWT with the enrollment
configuration before its best-effort inventory sync. Late responses cannot
overwrite a changed enrollment's persisted JWT. A saved JWT lets a restarted
agent continue without a valid SAK while the backend accepts and renews that JWT.
If it expires or is rejected, recovery requires a valid SAK.
JWT-to-JWT renewal remains supported for compatibility with the current backend;
requiring the SAK for every renewal is a separate backend protocol change.

For standalone telemetry without enrollment, the exporter uses its configured
token or sends without authentication. It checks enrollment before each upload,
so enrollment and unenrollment take effect without a restart. One enrollment
snapshot selects managed authentication and its backend destinations together.
Standalone tokens are sent only to the explicitly configured standalone endpoints,
even when an earlier metadata read populated backend URLs before unenrollment. Errors reading enrollment stop the upload rather than silently switching
authentication modes.

When telemetry uses the OTel gateway, the gateway owns its backend JWT; agents do
not send their JWTs to it. Metrics and logs share the gateway's authentication
extension. Both signals consume refresh headers on successful initial and retried
responses, and can re-enroll and replay a rejected request once. Concurrent
rejections share recovered credentials, and failed responses do not replace the
JWT. Gateway service-key rotation follows the mounted Secret behavior described
in [Helm installation](install-helm.md).
