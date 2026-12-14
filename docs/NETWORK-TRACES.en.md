# Bidirectional global routes and visitor access

[简体中文](NETWORK-TRACES.md) · English

Global Network runs two independent TCP traces for each selected direct link. The four China networks keep their one-way traces from a monitoring node to a carrier target. Upgrades start with an empty global selection, scheduling off and both public hop views off. Existing probes, China schedules and published host lists stay in place.

## Select links around one node

1. Open **Settings → Network and routing → Global Network** (系统设置 → 网络与路由 → 全球网络). Select a central node under 全球网络双向路由. From an individual link, use **全球网络 → 链路详情 → 双向路由 → 配置链路** to put that peer first.
2. Choose IPv4 or IPv6 and select peers. Search by name, IATA code or address. Select all applies only to eligible peers for the current node, family and filter. Selections persist across nodes and families.
3. Check the list. To trace links around A only, keep A ↔ B and A ↔ C and remove B ↔ C. Reverse entries and probe protocols for the same pair and family share one selection. New hosts do not join automatically.
4. Leave scheduling off for manual traces or set an interval of 1–168 hours. The default is 24 hours. Select **保存双向路由**. If another admin updated the configuration, reload it and merge your edits.
5. Select **立即追踪** in the link details. Results refresh when collection completes. Pick a timestamp to view both directions from one round. On a phone, switch between the two directions.

Candidates come from enabled direct probes between managed nodes. If the only targets are external, relayed or use another family, check the direct mesh under 探测目标. Each originating Agent needs the network probe module and a trace backend for that family. Both Agents must be online and out of maintenance. When only one direction has a usable origin and ingress, that direction can still collect a result.

The server checks for due links every 30 seconds. A newly scheduled link without history runs on the next available pass. At most four pairs run concurrently, with two pairs per node. Manual and scheduled traces share the latest sample time. Turning off the schedule preserves manual access. Deselecting a link stops tracing and withdraws public access to its details. Admin history remains subject to retention. Hop limit, probes per hop and retention follow the China trace settings.

## Read the results

- **Ingress and egress.** Each direction targets the peer's advertised ingress and mapped TCP port for the selected family. Egress is the source address observed on the Agent's current control connection. NAT, dual-stack hosts and policy routing can produce a different egress for application traffic. Missing observations for that family appear as unknown. Check both the local listener and external port mapping.
- **Private addresses and native IPv6.** When no mapping is advertised, a private address is used only if an existing direct probe already targets that host in that direction. For an external NAT path, check the host’s mapped address and port. If only private IPv4 is registered and no explicit mapping is set, a native IPv6 endpoint can be used when the only public IPv6 interface address matches the Agent’s control connection and the actual IPv6 listener matches the local port. Reachability still depends on the network.
- **Responses.** The destination can reply with a TCP refusal. An asterisk means that a hop did not reply. Later hops may still respond. Multiple addresses at one TTL represent distinct replies.
- **Differences.** The RTT difference is reverse RTT minus forward RTT. Both values measure round trips. The comparison aligns the observed AS sequences to the same direction and skips unknown segments. Matching sequences cannot establish exact hop symmetry.
- **History.** Both directions are stored together. Changing the selected source swaps the views and preserves each measured TTL order. Global and China history are separate. Deleting either host removes the associated global link selections and history.

## Publish to visitors

In **Settings → Public portal** (系统设置 → 游客面板自定义), enable network monitoring and review the two source lists. Set 中国四网逐跳路由 and 全球网络逐跳路由 independently. Global traces also require published mesh links, a peer allowed by the existing policy and an explicitly selected trace link. Publish and check the visitor preview.

Visitors can read the most recent 20 rounds. Global results use the selected public source as the origin. China traces match the current TCP target, address family, address and port. ICMP cells reuse the corresponding TCP trace only at the same address. Historical records without a port must match the target ID and address and have been collected since the target's last update. Early versions sometimes recorded a TCP trace under the ID of an earlier ICMP target. The server accepts that ID only if both targets are still enabled, match on source, address, city, carrier and family, and have not changed since collection. Disabling hop details preserves existing sanitized carrier summaries, map waypoints and latency charts.

The server filters all hop data before returning HTTP or MCP responses. IPv4 shows only the first two octets, such as `198.51.*.*`. IPv6 shows only the first 32 bits, such as `2001:db8:*:*:*:*:*:*`. Private, shared and invalid addresses are hidden. Matching prefixes can represent different routers. Responses omit raw hostnames, full addresses, internal IDs, free-form errors and reverse DNS. Visitors cannot trigger collection.
<!-- hm:if mcp -->

[See MCP permissions and arguments](MCP-GUIDE.en.md#network-monitoring-and-diagnostics)
<!-- hm:end -->
