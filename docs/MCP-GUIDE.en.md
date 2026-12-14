# HostMoon MCP guide

[简体中文](MCP-GUIDE.md) · English

## Connect a client

1. Go to **System settings → Access policy → MCP access restrictions** (系统设置 → 访问安全策略 → MCP 访问限制). Allow the client’s source IP and click **Save access policy** (保存访问策略).
2. Under **System settings → MCP** (系统设置 → MCP), enter a token name and choose its scope, expiration, and host restrictions. Click **Create token** (创建 Token). HostMoon shows the token only once. Before you leave the page, click **Copy JSON** (复制 JSON) under **Client configuration** (接入配置) and save the configuration securely.
3. Import the configuration into your client. Once connected, use `tools/list` to see the available tools and call `host_list` to check which hosts the token can access.

For manual setup, select Streamable HTTP, enter your endpoint URL (for example, `https://ops.example.com/mcp`), and set the `Authorization: Bearer <token>` request header.

The server listens on `127.0.0.1:18931` by default. If you use a reverse proxy or require ML-KEM key exchange, see [Network and privacy](DEPLOYMENT.en.md#network-and-privacy).

The same access rules apply to `/mcp` and the event stream at `/events/stream`.

- By default, MCP uses its own allowlist and skips the allowlist check if the list is empty. If MCP shares the admin allowlist, that list must contain at least one entry. If you combine both lists, the source IP must match an entry on either list.
- When public access is off, only the configured private networks can connect. With **Allow only managed node IPs** (仅允许已纳管节点 IP 访问) enabled, the source must exactly match a verified egress of an online Agent. The gateway recognizes the control connection’s source for the life of that session. All allowlist, encryption and token checks still apply.
- Global Admins can use `system_settings_manage` with `get_access_policy` to check `current_client_ip` and `current_client_is_managed_egress` for the current request. Use `set_access_policy` with `payload.mcp_managed_egress_only` to change this setting. It defaults to off.

<!-- hm:if network -->
### Dual-stack egress

When the Agent and gateway both support dual stack, MCP can use IPv6 while the control connection uses IPv4, or vice versa. With the restriction enabled, the server requests a separate mTLS callback from each eligible Agent. The Agent needs network probe support, permission to run TLS diagnostics and connectivity to the configured Agent gateway over the other IP family. The gateway must see the real source. Only the control connection’s egress qualifies until the callback succeeds.

The gateway checks the callback certificate, active installation, IP family and matching control-channel response. It normally verifies the additional public IP every 40 seconds. The proof expires within 90 seconds. Failed attempts cannot renew it. A new observed address replaces the old one. Disconnecting the control session, revoking the installation or updating the access policy invalidates the proof. Unauthenticated requests never trigger probes. Reported interfaces, DNS records, previous addresses and route-trace results cannot establish eligibility.
<!-- hm:end -->

## Tool reference

The three permission levels, from lowest to highest, are Read-only (`read_only`), Operator (`ops_standard`), and Admin (`admin_full`). **Global** means the token must have no host or tag restrictions.

For tools with multiple actions, set `action` to the operation you want. For a single host, call `host_list` and pass the corresponding `host_id`. To see all parameters, call `tools/list` and check the tool’s `inputSchema`.

### Hosts and groups

| Tool | Minimum access | Usage and actions |
|---|---|---|
| `fleet_overview` | Read-only | Check fleet health, online status, traffic, and alerts. |
| `host_list` | Read-only | List hosts and filter by `region` or `tag`. |
| `host_get` | Read-only | View host configuration, version, latest metrics, billing, and 95th-percentile bandwidth. |
| `host_nics` | Read-only | List network interfaces and identify the primary interface. Pass `refresh=true` to refresh immediately. |
| `host_create` | Global Admin | Supply a `name` to create a host. Set `kind` to `agent` or `passive`. |
| `host_update` | Admin | Update the configuration with `patch`. Reading or changing Direct SSH settings requires Global Admin access. |
| `host_delete` | Admin | Revoke the certificate and delete the host. Pass `purge_metrics=true` to delete its metrics too. |
| `host_install_cmd` | Admin | Reissue a one-time installation token and get the install and uninstall commands. |
| `host_self_uninstall` | Admin | Uninstall the agent and revoke its certificate. Pass `purge=true` to remove the binary, configuration, and certificates. Check for `cleanup_status=completed` to confirm cleanup. |
| `host_upgrade` | Admin | Upgrade an online node. Check for `online_confirmed=true` to confirm the new version is online. |
| `host_upgrade_all` | Global Admin | Upgrade online nodes in bulk. If `migration_required=true`, [migrate the existing configuration](MODULES.en.md#switching-modules) first. |
| `folder_manage` | Read-only | `list`. Global Operators can also use `upsert` and `delete`. |

<!-- hm:if network -->
### Network monitoring and diagnostics

| Tool | Minimum access | Usage and actions |
|---|---|---|
| `network_overview` | Read-only | Query topology and rankings by `source_host_id`. For direct peers, `global_trace_families` maps peer host IDs to address families with retained route history. Both endpoints must be in scope. Read the rounds with `network_trace_manage.history`. |
| `network_backbone` | Read-only | View the backbone interconnection matrix and city topology. |
| `network_series` | Read-only | Use `single` or `batch` to query latency and packet loss. Pass up to 48 entries in `items`. |
| `network_diagnose_now` | Read-only | Run a probe immediately with `source_host_id` and `target_host_id`. Optionally specify `relay_host_id`. |
| `network_probe_manage` | Read-only | `list`. Pass `source_host_id` and `include_schedule=true` to view the probe schedule. |
| `network_probe_manage` | Operator | `upsert`, `delete`, `apply_china_isp`, `enable_host_tcp_mesh`. To delete targets, pass one `target_id` or up to 500 `target_ids`. |
| `network_probe_manage` | Global Operator | `sync_mesh`. Only `reconcile=true` removes automatically created targets that fall outside the policy or exceed the budget. |
| `network_bandwidth_manage` | Operator | `start`, `get`, `cancel`. Pass `test_id` to check or cancel a test. |
| `network_relay_manage` | Read-only | `list`, `evaluate`. Operators can also use `upsert` and `delete`. |
| `network_trace_manage` | Read-only | `list_latest`, `history`, `nodes_status`, `list_geo_overrides`, `get_settings` |
| `network_trace_manage` | Operator | `run`. Global Operators can also use `upsert_geo_override` and `delete_geo_override`. |
| `network_trace_manage` | Global Admin | `set_settings`, `test_v4_token`, `get_global_settings`, `set_global_settings` |
| `system_settings_manage` | Read-only | `get_network_probe_settings`. Global Admins can also use `set_network_probe_settings`. |
| `public_portal_query` | Read-only | `network`, `network_series`, `network_traces`. In the target rankings from `overview` or `network`, group peers by `peer_public_id`. Each entry in `trace_targets` maps a published family with records to its `public_target_id` for history queries. For batch queries, pass up to 48 entries in `items`. |

When adding or editing an external target with `upsert`, specify `target.target_addr`. TCP and TLS also require `target.target_port` (1–65535). ICMP needs no port.

**China ISP targets** start empty. Use `system_info_query` with `geo_catalog` to look up provinces, cities, and IATA codes in `china_probe_cities`. Only Global Admins can view the template (`china_isp`) or replace it with `set_network_probe_settings` by passing `payload.china_isp_targets`. Omit the array to keep the targets or pass `[]` to clear them. Before the first save, `china_isp_configured` is `false`.

Each entry requires an `iata` code from the catalog, `isp` (`电信`, `联通`, `移动`, `教育网`), `family` (`ipv4`, `ipv6`), `address` (a domain name or an IP of the specified family), and `tcp_port` (1–65535). Configure only the routes you need, with one entry per city, ISP, and address family combination.

Operators can use `apply_china_isp` with `source_host_id` to apply the template to an authorized host. Applying an empty template removes targets managed by the template on that host. The response reports counts in `added`, `updated`, and `removed`.

**[Bidirectional global routes](NETWORK-TRACES.en.md)** use `network_trace_manage`. Each Agent originates its own trace. TCP is the default.

1. Call `get_global_settings` for `config`, `nodes` and `candidates`. The globe locates nodes by `lat` and `lon` and identifies links by `a`, `b` and `family`. Each candidate lists usable protocols in `from_a` (A → B) and `from_b` (B → A). The legacy `reason` and `warning` fields describe TCP. `private` marks a private ingress. `native_ipv6` marks a native IPv6 address checked against the interface, control connection and listener.
2. Pass the optional `preview_public_egress_host_ids` array to `get_global_settings` to preview a complete draft list. Pass `[]` to preview disabling all overrides, or omit it to use the saved list. The preview recalculates `nodes` and `candidates` and returns the saved `config` unchanged. Preview and history requests never start probes.
3. Call `set_global_settings` with `global_config` containing the current `revision`, schedule switch `enabled`, `interval_hours` (1–168) and the complete `links` array. Each link specifies host IDs `a`, `b` and `family` (`ipv4` or `ipv6`). Set `enabled=false` and `links=[]` to clear the selection. Reload after a revision conflict. Optionally set `global_config.public_egress_host_ids` to the full list of NAT hosts to trace via their public IPv4 egress. Omitting it preserves the list. Passing `[]` disables all overrides. The list can be updated while preserving all links and the schedule.
   - Set `protocol` to `tcp`, `udp` or `icmp` for both directions. The optional `a_port` targets A on B → A and `b_port` targets B on A → B. Set either to 1–65535 or use 0 for the Agent default. ICMP retains the settings but sends no port.
   - Supplying only `a`, `b` and `family` preserves existing options. New links default to automatic ports and TCP. Supplying any option replaces the set, with omitted ports set to automatic and the protocol defaulting to TCP. For example, `{"a":"host_a","b":"host_b","family":"ipv4","protocol":"udp","a_port":33434,"b_port":33435}`. Conflicting mirror entries are rejected.
4. For a selected link, call `run` with `source_host_id`, `target_host_id` and `family`. Operator access to both hosts is required. After `accepted`, call `history` with the same fields to check `running` and `items`. Each round includes `forward` and `reverse` relative to the selected source. China traces continue to use `iata` and `isp`. Omit `target_host_id` for China targets. The top-level `protocol`, `source_port` and `target_port` describe the current configuration. Each direction in `items` keeps its measured `protocol` and `target_port`. ICMP omits ports. Public history exposes only the protocol and masked path.
5. A destination with `ipv4.use_public_egress` enabled uses `egress_port` for the trace. `egress_source` is `control` for an IPv4 control connection or `probe` for a separate IPv4 mTLS connection. An unknown `egress` is checked during collection. IPv6 and regular probes are unaffected. In both admin and visitor history, `used_public_egress` means that the trace targets the public egress. Its response cannot verify reachability of the private host. Visitor data omits raw addresses, ports and egress settings.
6. Global Admins can use `system_settings_manage` with `get_public_portal` to read the current version, then `set_public_portal` with `payload.projection_version` and the desired `show_china_traces` and/or `show_global_traces` fields. Both default to off. Use `public_portal_query` with `network` to find entries with `trace_enabled`. Call `network_traces` with `source_public_id` and `public_target_id` for up to 20 read-only rounds. IPv4 shows the first two octets, IPv6 the first 32 bits. Hostnames and private addresses stay hidden.

**Reading route history** with `network_trace_manage` and `history` returns per-hop MTR data. For global routes, supply `source_host_id`, `target_host_id` and `family`. Both endpoints must be in scope on every page. For a China ISP route, supply `source_host_id`, `iata`, `isp` and `family`. For example, use `{"action":"history","source_host_id":"host_a","iata":"PEK","isp":"联通","family":"ipv4","limit":100}`. China ISP queries covering multiple routes only return recent records from visible sources and do not support pagination.

Single-route results are ordered newest first. The default `limit` is 30 rounds per page, with a maximum of 100. Omit `cursor` on the first page. To read older rounds, keep the route parameters unchanged and pass each `next_cursor` as the next request’s `cursor` until the response omits `next_cursor`. When grouping changes by day using `collected_at`, distinguish rounds at the same timestamp by `history_id` on global routes and `id` on China ISP routes. For a China ISP route, `can_run` indicates permission to start a trace. For a global route, it also reflects current link availability. Both responses include `can_edit_geo`, which is true only for Operators and Admins without host or tag restrictions. Public history remains limited to the latest 20 masked rounds and omits round IDs, cursors and cache revisions.

When caching pages for one route, compare `history_revision` across responses. It may change after history cleanup, removal of a host with stored rounds, a geolocation edit or a service restart. If it changes, reload from the first page to avoid combining different revisions. Routine collection adds new rounds without changing the revision.

For a single China ISP route, `run` returns a saved `record`. Check `record.success` and `record.error` for the trace outcome. If the request produces no saved round, for instance because the node lacks the selected IP stack, the call returns an error and records a failed audit entry.

<!-- hm:end -->
### Metrics, storage, and backups

| Tool | Minimum access | Usage and actions |
|---|---|---|
| `metric_host_series` | Read-only | Query historical metrics with `hours` or a range defined by `from_ms` and `to_ms`. Use `include_summary` and `include_timeline` to include a summary and timeline. |
| `metric_purge` | Admin | Use `older_than_days` to delete metrics older than a given number of days, or `purge_all=true` to delete all metrics. |
| `storage_retention_manage` | Read-only | `get_usage`, `get_host_retention`. Global Read-only access also allows `get_retention`. |
| `storage_retention_manage` | Admin | `set_host_retention` requires `host_id` and `policy`. |
| `storage_retention_manage` | Global Admin | `set_retention`, `enforce_retention`, `backup_meta`. Resume a backup download with `snapshot_id` and `offset`, or pass `output_path` to save it on the control plane. |

### Commands, files, and run history

| Tool | Minimum access | Usage and actions |
|---|---|---|
| `exec_command` | Operator | Pass a shell or Python script in `script` and use `wait_seconds` to wait for the result. |
| `file_transfer` | Operator | Transfer files between hosts with `source_host_id`, `source_path`, `destination_host_id`, and `destination_path`. |
| `host_file` | Operator | Specify a `path` for `stat`, `list`, `read`, `write`, `mkdir`, or `delete`. |
| `run_query` | Read-only | `list`, `get`. Operators can specify a `run_id` for `cancel`, `redispatch`, or `reconcile`. Omit `resolution` during reconciliation to check only for a missing receipt. |

When reading a file or downloading an agent binary in chunks, start at `offset=0`. To resume, use the previous response’s `next_offset` as `offset` and the first chunk’s `file_sha256` as `expected_sha256`. Verify each chunk’s `chunk_sha256` and the SHA-256 hash of the complete file. For chunked writes, set `stage` to `begin`, `append`, and `commit` in order. Use `abort` to cancel.

### Alerts, identity, and system settings

| Tool | Minimum access | Usage and actions |
|---|---|---|
| `incident_context` | Read-only | Pass `incident_id` to view alert details, host metrics, and recent runs. |
| `alert_manage` | Read-only | `list_rules`, `preview_rule`, `list_incidents` |
| `alert_manage` | Operator | `upsert_rule`, `delete_rule`, `ack_incident` |
| `alert_manage` | Global Admin | `list_channels`, `upsert_channel`, `delete_channel`, `test_channel`. Supply credentials again when changing the delivery address or authorization scope. |
| `auth_security_manage` | Read-only | `whoami`, `passkey_status` |
| `auth_security_manage` | Global Admin | `list_passkeys`, `delete_passkey`, `revoke_web_sessions`, `change_password`, `disable_password` |
| `direct_ssh_manage` | Global Admin | `get_settings`, `update_settings`, `issue_grant`, `get_grant`, `list_connections`, `revoke_connection`, `migrate_policy`, `batch_enable`, `exec_ssh`, `open_session`, `session_io`, `close_session` |
| `system_settings_manage` | Admin | `create_token` can only issue tokens within the caller’s access scope. |
| `system_settings_manage` | Global Admin | `get_access_policy`, `set_access_policy`, `get_public_portal`, `set_public_portal`, `list_tokens`, `revoke_token`, `list_audits` |
| `public_portal_query` | Read-only | `overview` and `summary` return sanitized public dashboard data. |
| `system_info_query` | Read-only | `healthz`, `system_info`, `geo_catalog`, `bootstrap_install_script`, `bootstrap_binary_info`, `poll_events` |

<!-- hm:if webssh -->
Global Admins can use `direct_ssh_manage` with `list_web_sessions` and `close_web_session` to view and close browser terminal sessions.

<!-- hm:end -->
- To save public dashboard changes, send a `payload` containing the `projection_version` you just read and the fields you changed. If the versions conflict, fetch the settings again.
- To download an agent binary, pass `os`, `arch`, and `include_content=true`.
- To subscribe to events, use `poll_events` with `wait_seconds` to wait for new events. Pass the previous response’s `next_cursor` or `last_event_id` as `after_event_id`. If you connect directly to `/events/stream`, use `Last-Event-ID` to resume.
