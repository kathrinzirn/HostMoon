# HostMoon MCP 接入指南

简体中文 · [English](MCP-GUIDE.en.md)

## 连接客户端

1. 在 **系统设置 → 访问安全策略 → MCP 访问限制** 中允许客户端的来源 IP，点击「保存访问策略」。
2. 在 **系统设置 → MCP** 中填写名称，选择权限、有效期和主机范围，点击「创建 Token」。离开页面前，点击「接入配置」中的「复制 JSON」并妥善保存。明文令牌只显示一次。
3. 将配置导入客户端。连接后用 `tools/list` 查看可用工具，调用 `host_list` 核对主机范围。

手动接入时，选择 Streamable HTTP，填写实际地址（如 `https://ops.example.com/mcp`）和请求头 `Authorization: Bearer <令牌>`。

服务默认监听 `127.0.0.1:18931`。使用反向代理或要求 ML-KEM 加密时，参见[网络与隐私](DEPLOYMENT.md#网络与隐私)。

`/mcp` 与事件订阅 `/events/stream` 共用访问限制。

- 默认使用独立白名单，留空时跳过白名单检查。共用管理端名单时，该名单不能为空。合并两份名单时，来源 IP 须匹配其中一份。
- 关闭公网访问后仅允许指定内网。开启「仅允许已纳管节点 IP 访问」后，还需精确匹配在线 Agent 的已验证出口。控制连接的实际来源在该会话内有效。白名单、加密要求和 Token 权限仍然生效。
- 全局管理员使用 `system_settings_manage` 的 `get_access_policy` 查看当前请求的 `current_client_ip` 和 `current_client_is_managed_egress`。使用 `set_access_policy` 的 `payload.mcp_managed_egress_only` 修改开关，默认关闭。

<!-- hm:if network -->
### 双栈节点出口

当 Agent 和网关均支持双栈时，控制连接可走 IPv4，MCP 可走 IPv6，反向同理。服务器在启用出口限制后，按会话向支持网络探测的节点下发独立的 mTLS 回连验证。节点需要能用另一地址族访问配置的 Agent 网关，并允许 TLS 诊断。网关须能看到实际来源。首次验证完成前只认可控制连接的出口。

网关核对回连证书、当前安装、地址族和同轮控制通道回执。另一族的单个公网地址通常每 40 秒复核，证明最多有效 90 秒。失败不续期，换址立即替换，控制连接断开、安装吊销或访问策略更新后旧证明失效。未认证请求不会触发探测。网卡上报、DNS 记录、历史地址和路由追踪结果均不作为准入凭据。
<!-- hm:end -->

## 工具速查

权限从低到高为只读（`read_only`）、运维（`ops_standard`）、管理（`admin_full`）。标有「全局」的操作要求令牌不受主机或标签限制。

多操作工具用 `action` 指定操作。单机操作传 `host_list` 返回的 `host_id`。完整参数见 `tools/list` 返回的 `inputSchema`。

### 主机与分组

| 工具 | 最低权限 | 用途与操作 |
|---|---|---|
| `fleet_overview` | 只读 | 集群健康、在线状态、流量与告警 |
| `host_list` | 只读 | 主机清单，可按 `region`、`tag` 筛选 |
| `host_get` | 只读 | 主机配置、版本、最新指标、账单与 95 分位带宽 |
| `host_nics` | 只读 | 网卡与主网卡，传 `refresh=true` 即时刷新 |
| `host_create` | 全局管理 | 传 `name` 创建主机，`kind` 可选 `agent` 或 `passive` |
| `host_update` | 管理 | 用 `patch` 更新配置。读写 SSH 直连配置需全局管理权限 |
| `host_delete` | 管理 | 吊销证书并删除主机，`purge_metrics=true` 同时清除指标 |
| `host_install_cmd` | 管理 | 重新签发一次性安装令牌，获取安装和卸载命令 |
| `host_self_uninstall` | 管理 | 卸载并吊销证书，`purge=true` 清除程序、配置和证书。以 `cleanup_status=completed` 确认清理完成 |
| `host_upgrade` | 管理 | 升级在线节点，以 `online_confirmed=true` 确认新版本上线 |
| `host_upgrade_all` | 全局管理 | 批量升级在线节点。若 `migration_required=true`，先[迁移现有配置](MODULES.md#切换模块) |
| `folder_manage` | 只读 | `list`。全局运维可用 `upsert`、`delete` |

<!-- hm:if network -->
### 网络观测与诊断

| 工具 | 最低权限 | 用途与操作 |
|---|---|---|
| `network_overview` | 只读 | 按 `source_host_id` 查询网络拓扑与节点排行。`global_trace_families` 按直连对端主机 ID 列出有路由历史的地址族，要求两端均在授权范围内。用 `network_trace_manage.history` 查看记录 |
| `network_backbone` | 只读 | 骨干网互联矩阵与城市拓扑 |
| `network_series` | 只读 | `single`、`batch` 查询延迟与丢包，`items` 最多 48 条 |
| `network_diagnose_now` | 只读 | 传 `source_host_id`、`target_host_id` 即时探测，可指定 `relay_host_id` |
| `network_probe_manage` | 只读 | `list`，传 `source_host_id` 和 `include_schedule=true` 查看调度情况 |
| `network_probe_manage` | 运维 | `upsert`、`delete`、`apply_china_isp`、`enable_host_tcp_mesh`。删除传 `target_id` 或最多 500 个 `target_ids` |
| `network_probe_manage` | 全局运维 | `sync_mesh`，仅 `reconcile=true` 清理策略外或超预算的自动目标 |
| `network_bandwidth_manage` | 运维 | `start`、`get`、`cancel`。查询和取消传 `test_id` |
| `network_relay_manage` | 只读 | `list`、`evaluate`。运维可用 `upsert`、`delete` |
| `network_trace_manage` | 只读 | `list_latest`、`history`、`nodes_status`、`list_geo_overrides`、`get_settings` |
| `network_trace_manage` | 运维 | `run`。全局运维可用 `upsert_geo_override`、`delete_geo_override` |
| `network_trace_manage` | 全局管理 | `set_settings`、`test_v4_token`、`get_global_settings`、`set_global_settings` |
| `system_settings_manage` | 只读 | `get_network_probe_settings`。全局管理可用 `set_network_probe_settings` |
| `public_portal_query` | 只读 | `network`、`network_series`、`network_traces`。在 `overview` 或 `network` 的目标排行中，按 `peer_public_id` 合并同一对端。`trace_targets` 以地址族为键，值为可读取历史的 `public_target_id`。批量查询传 `items`，最多 48 条 |

手工添加或修改外部目标时，用 `upsert` 填写 `target.target_addr`。TCP 和 TLS 还须填写 `target.target_port`（1–65535），ICMP 无需端口。

**中国四网目标**默认为空。`system_info_query` 的 `geo_catalog` 返回省市与 IATA 对照表 `china_probe_cities`。仅全局管理员可查看模板（`china_isp`）或用 `set_network_probe_settings` 整体替换 `payload.china_isp_targets`。省略保留，`[]` 清空，首次保存前 `china_isp_configured` 为 `false`。

每项填写目录中的 `iata`、`isp`（`电信`、`联通`、`移动`、`教育网`）、`family`（`ipv4`、`ipv6`）、`address`（域名或同地址族 IP）和 `tcp_port`（1–65535）。每个城市、运营商和地址族组合最多一项，只需配置要探测的线路。

运维人员用 `apply_china_isp` 和 `source_host_id` 将模板应用到授权主机。应用空模板会移除该主机上由模板管理的目标。返回的 `added`、`updated`、`removed` 分别是新增、更新和移除数量。

**[全球网络双向路由](NETWORK-TRACES.md)** 使用 `network_trace_manage`。两端 Agent 分别发起追踪，默认使用 TCP。

1. 用 `get_global_settings` 读取 `config`、`nodes`、`candidates`。地球用 `lat`、`lon` 定位节点，用 `a`、`b` 和 `family` 区分连线。候选的 `from_a` 和 `from_b` 分别列出 A → B、B → A 可用协议，`reason` 和 `warning` 沿用默认 TCP 的提示。`private` 表示内网入口，`native_ipv6` 表示已核对网卡、控制连接和监听的原生 IPv6 入口。
2. 在 `get_global_settings` 传可选参数 `preview_public_egress_host_ids`，按完整草稿名单预览公网出口策略。`[]` 预览全关，省略使用已保存名单。预览仅更新响应中的 `nodes` 和 `candidates`，`config` 仍返回已保存版本。预览和查历史均不发起探测。
3. 用 `set_global_settings` 提交 `global_config`，包括当前 `revision`、定时开关 `enabled`、间隔 `interval_hours`（1–168）和完整的 `links` 数组。每项只需主机 ID `a`、`b` 和 `family`（`ipv4` 或 `ipv6`）。`enabled=false` 和 `links=[]` 可清空选择。版本冲突时重新读取。可同时指定 `global_config.public_egress_host_ids` 作为开启反向公网出口追踪的完整 NAT 节点名单，省略保留，`[]` 全关。可单独开启出口选项，保持已有链路和定时策略不变。
   - 每条链路可选 `protocol`（`tcp`、`udp`、`icmp`），去回程共用。`a_port` 指向 A（B → A），`b_port` 指向 B（A → B）。取值 1–65535 或 0（跟随 Agent），ICMP 保留设置但不发送端口。
   - 仅提交 `a`、`b`、`family` 时保留原设置，新链路默认 TCP 和自动端口。提供任一选项时整体替换，缺省协议为 TCP，缺省端口为自动。例如 `{"a":"host_a","b":"host_b","family":"ipv4","protocol":"udp","a_port":33434,"b_port":33435}`。同一链路的镜像设置冲突会被拒绝。
4. 对已选链路，用 `run` 同时指定 `source_host_id`、`target_host_id`、`family`。调用方须有两端的运维权限。收到 `accepted` 后，以相同参数调用 `history` 查询 `running` 和 `items`。每轮按所选源返回 `forward` 和 `reverse`。四网查询和采集沿用 `iata`、`isp`，不要与 `target_host_id` 混用。顶层 `protocol`、`source_port`、`target_port` 表示当前设置。`items` 各方向的 `protocol`、`target_port` 表示当轮实际使用值，ICMP 不含端口。游客只看到协议与脱敏路径。
5. 目的节点的 `ipv4.use_public_egress` 表示已开启该选项，`egress_port` 是追踪端口。`egress_source` 为 `control`（IPv4 控制连接）或 `probe`（独立 IPv4 mTLS 回连）。`egress` 未知时，采集阶段再观测。IPv6 和普通互测不受影响。管理端和游客端历史的 `used_public_egress` 表示该方向实测目标是公网出口，不能据此判断内网主机可达。游客响应不含原始地址、端口和出口设置。
6. 全局管理员通过 `system_settings_manage` 的 `get_public_portal` 读取版本，再用 `set_public_portal` 提交 `payload.projection_version` 与 `show_china_traces`、`show_global_traces` 中需要更新的字段。开关默认关闭。游客查询通过 `public_portal_query` 的 `network` 取得 `trace_enabled`，再用 `network_traces` 和 `source_public_id`、`public_target_id` 读取最多 20 轮只读历史。IPv4 仅保留前两段，IPv6 仅保留前 32 位，主机名及内网地址隐藏。

**查询路由历史**时，用 `network_trace_manage` 的 `history` 读取 MTR 逐跳数据。全球网络需指定 `source_host_id`、`target_host_id` 和 `family`，每页都校验双端读取权限。中国四网指定 `source_host_id`、`iata`、`isp` 和 `family`，例如 `{"action":"history","source_host_id":"host_a","iata":"PEK","isp":"联通","family":"ipv4","limit":100}`。四网混合查询仅返回可见源的近期记录，不提供翻页。

单条线路按采集时间从新到旧返回，每页 `limit` 默认 30，最多 100。首屏省略 `cursor`，查询更早记录时保持线路参数不变，将上页 `next_cursor` 原样传给 `cursor`，直到响应不再包含 `next_cursor`。按 `collected_at` 汇总每日变化时，用全球轮次的 `history_id` 或四网轮次的 `id` 区分同一时刻的多条记录。四网单线的 `can_run` 表示调用方有手动追踪权限，全球的 `can_run` 还取决于当前链路状态。两类历史的 `can_edit_geo` 表示是否可以编辑跳点 IP 地理标定，只有不受主机和标签限制的运维或管理员拥有此权限。游客始终只能读取最近 20 轮脱敏记录，不返回轮次 ID、游标或缓存版本。

缓存单条线路的旧页时，比较各次响应的 `history_revision`。清理历史、删除有记录的主机、更改地理标定或服务重启后，该值可能变化。此时从第一页重新读取，避免拼接不同版本。普通采集只增加新轮次，不改变此值。

四网单线 `run` 返回已写入历史的 `record`，用 `record.success` 和 `record.error` 判断追踪结果。节点缺少所选协议栈等导致未生成历史记录时，调用直接返回错误并记入失败审计。

<!-- hm:end -->
### 指标、存储与备份

| 工具 | 最低权限 | 用途与操作 |
|---|---|---|
| `metric_host_series` | 只读 | 按 `hours` 或 `from_ms`、`to_ms` 查询历史指标。用 `include_summary`、`include_timeline` 附带汇总和时间线 |
| `metric_purge` | 管理 | 用 `older_than_days` 清除指定天数前的指标，或用 `purge_all=true` 全部清除 |
| `storage_retention_manage` | 只读 | `get_usage`、`get_host_retention`。全局只读可用 `get_retention` |
| `storage_retention_manage` | 管理 | `set_host_retention`，传 `host_id` 与 `policy` |
| `storage_retention_manage` | 全局管理 | `set_retention`、`enforce_retention`、`backup_meta`。备份用 `snapshot_id` 和 `offset` 续传，或传 `output_path` 保存到控制面 |

### 命令、文件与执行记录

| 工具 | 最低权限 | 用途与操作 |
|---|---|---|
| `exec_command` | 运维 | 用 `script` 执行 Shell 或 Python 脚本，传 `wait_seconds` 等待结果 |
| `file_transfer` | 运维 | 跨主机传输，传 `source_host_id`、`source_path`、`destination_host_id`、`destination_path` |
| `host_file` | 运维 | 对 `path` 执行 `stat`、`list`、`read`、`write`、`mkdir`、`delete` |
| `run_query` | 只读 | `list`、`get`。运维可按 `run_id` 执行 `cancel`、`redispatch`、`reconcile`。对账时省略 `resolution` 仅补查回执 |

分块读取文件或下载节点程序时，从 `offset=0` 开始。续传用上次的 `next_offset` 作为 `offset`，用首块的 `file_sha256` 作为 `expected_sha256`。校验每块的 `chunk_sha256` 和整份文件的 SHA-256。分块写入用 `stage` 依次指定 `begin`、`append`、`commit`，取消时用 `abort`。

### 告警、身份与系统设置

| 工具 | 最低权限 | 用途与操作 |
|---|---|---|
| `incident_context` | 只读 | 按 `incident_id` 查看告警详情、主机指标和近期执行记录 |
| `alert_manage` | 只读 | `list_rules`、`preview_rule`、`list_incidents` |
| `alert_manage` | 运维 | `upsert_rule`、`delete_rule`、`ack_incident` |
| `alert_manage` | 全局管理 | `list_channels`、`upsert_channel`、`delete_channel`、`test_channel`。更改投递地址或授权范围时重新提供凭据 |
| `auth_security_manage` | 只读 | `whoami`、`passkey_status` |
| `auth_security_manage` | 全局管理 | `list_passkeys`、`delete_passkey`、`revoke_web_sessions`、`change_password`、`disable_password` |
| `direct_ssh_manage` | 全局管理 | `get_settings`、`update_settings`、`issue_grant`、`get_grant`、`list_connections`、`revoke_connection`、`migrate_policy`、`batch_enable`、`exec_ssh`、`open_session`、`session_io`、`close_session` |
| `system_settings_manage` | 管理 | `create_token` 只能在现有权限范围内签发令牌 |
| `system_settings_manage` | 全局管理 | `get_access_policy`、`set_access_policy`、`get_public_portal`、`set_public_portal`、`list_tokens`、`revoke_token`、`list_audits` |
| `public_portal_query` | 只读 | `overview`、`summary` 返回脱敏的游客面板数据 |
| `system_info_query` | 只读 | `healthz`、`system_info`、`geo_catalog`、`bootstrap_install_script`、`bootstrap_binary_info`、`poll_events` |

<!-- hm:if webssh -->
全局管理员可用 `direct_ssh_manage` 的 `list_web_sessions`、`close_web_session` 查看和关闭浏览器终端会话。

<!-- hm:end -->
- 保存游客面板时，在 `payload` 中提交刚读取的 `projection_version` 和改动字段。版本冲突时重新读取。
- 下载节点程序时，传 `os`、`arch` 和 `include_content=true`。
- 订阅事件时，`poll_events` 用 `wait_seconds` 等待新事件，用上次的 `next_cursor` 或 `last_event_id` 作为 `after_event_id`。直接连接 `/events/stream` 时用 `Last-Event-ID` 续订。
