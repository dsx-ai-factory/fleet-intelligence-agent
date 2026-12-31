# osquery extension

fleetint can serve its GPU data to a local osqueryd as three extension tables: `fleetint_gpus`, `fleetint_gpu_health` and `fleetint_info`.

It's off by default. When on, fleetint connects to osqueryd's extension socket as a client and registers the tables under the extension name `fleetint`. It registers again whenever osqueryd restarts.

- No extra process runs.
- Nothing has to be added to osqueryd's `extensions.load`.
- osqueryd must allow extensions (`--disable_extensions=false`).

## Enable it

| Variable | Purpose | Default |
|---|---|---|
| `FLEETINT_OSQUERY_EXTENSION_ENABLED` | Serve the tables | `false` |
| `FLEETINT_OSQUERY_EXTENSION_SOCKET` | osqueryd's extension socket: an absolute path of at most 97 characters | `/opt/orbit/orbit-osquery.em` (orbit on bare metal) |
| `FLEETINT_OSQUERY_EXTENSION_REFRESH_INTERVAL` | How often the GPU table is collected; minimum `1m` | `30m` |
| `FLEETINT_OSQUERY_EXTENSION_NVIDIA_SMI` | nvidia-smi binary for the two part-number columns. Set it empty to skip nvidia-smi | `nvidia-smi` |

Set them in `/etc/default/fleetint` or a `fleetintd.service` drop-in.

fleetint waits for the socket, so it can start before osqueryd. Check the registration from osquery:

```sql
SELECT name, version FROM osquery_extensions WHERE name = 'fleetint';
SELECT * FROM fleetint_info;
```

## How data is collected

The GPU table is collected when fleetint starts and then every refresh interval. Queries are served from memory, so a query never calls DCGM, NVML or nvidia-smi.

The default is 30 minutes, because GPU inventory rarely changes.

## `fleetint_gpus`

The first 35 columns have the names and order of `nvidia_gpus` in the nvidia-smi extension (v0.3.1). A query moves from one table to the other by changing only the table name.

- **Types:** all 35 are TEXT, as nvidia-smi prints them.
- **Unknown values:** a value nvidia-smi reports as N/A is empty.
- **Extra column:** `collected_at` is the collection time in Unix seconds.

Each row is layered from up to three sources. A later source replaces a value only with a non-empty one.

1. **FI's DCGM inventory**, the data fleetint already collects. This is the only source for the `platform_*` columns and `fabric_guid`.
2. **NVML**, read directly and formatted as nvidia-smi prints it. NVML symbols that older drivers lack are looked up before they are called.
3. **`nvidia-smi -q -x`**, run once per refresh. It is used only for `gpu_part_number` and `gpu_fru_part_number`, which no NVML or DCGM API exposes.

| Columns | Source |
|---|---|
| `uuid`, `index`, `serial`, `model`, `vbios_version`, `bus_id`, `driver_version`, `cuda_version`, `compute_capability`, `memory_total_mib`, `product_brand` | NVML, falling back to DCGM |
| `inforom_oem_version`, `inforom_ecc_version`, `inforom_power_version`, `inforom_image_version`, `pci_device_id`, `pci_sub_device_id`, `board_part_number`, `gsp_firmware_version`, `architecture`, `fabric_state`, `fabric_status` | NVML |
| `fabric_clique_id`, `fabric_cluster_uuid` | NVML once fabric registration has completed, falling back to DCGM |
| `nvlink_status`, `gpu_nvlink_firmware_version` | NVML (see the format note below) |
| `fabric_guid`, `platform_chassis_serial_number`, `platform_slot_number`, `platform_tray_index`, `platform_host_id`, `platform_module_id`, `platform_peer_type` | DCGM |
| `gpu_part_number`, `gpu_fru_part_number` | nvidia-smi |

**Format note.** Two columns have formats that may differ from `nvidia_gpus`; compare them on a real host before moving queries.
- `nvlink_status` is a JSON array ordered by link, such as `[{"link":0,"state":"active"}]`.
- `gpu_nvlink_firmware_version` lists the GPU's NVLink firmware versions as `major.minor.subminor`, comma-separated.

`nvidia_nvlink`, the nvidia-smi extension's NVSwitch table, has no fleetint counterpart yet.

### Checking parity on a host

With both extensions loaded, this lists every row where a column differs. Repeat the `UNION ALL` branch for each column to compare.

```sql
SELECT n.uuid, 'serial' AS col, n.serial AS nvidia_smi, f.serial AS fleetint
  FROM nvidia_gpus n LEFT JOIN fleetint_gpus f USING (uuid) WHERE n.serial IS NOT f.serial
UNION ALL
SELECT n.uuid, 'vbios_version', n.vbios_version, f.vbios_version
  FROM nvidia_gpus n LEFT JOIN fleetint_gpus f USING (uuid) WHERE n.vbios_version IS NOT f.vbios_version;
```

## `fleetint_gpu_health`

There is one row per health state of fleetint's GPU components (`accelerator-nvidia-*`). When a state lists per-device incidents, there is one row per incident instead.

| Column | Meaning |
|---|---|
| `component`, `state` | Component and state name |
| `health` | `Healthy`, `Degraded` or `Unhealthy`, for the incident when there is one |
| `reason`, `error` | Why the state isn't healthy |
| `entity_id`, `message` | The affected device and the incident message, when there is an incident |
| `time` | When the state was set, in Unix seconds |

This table is read live from the components' latest results.

## `fleetint_info`

One row:
- agent `version`, `revision`, `build_timestamp` and `agent_id`;
- the `extension` name, `socket_path` and `refresh_interval_seconds`;
- about the GPU table: `gpus_collected_at`, `gpu_count`, `gpu_sources` (the sources that returned data) and `gpu_errors` (per-source failures).
