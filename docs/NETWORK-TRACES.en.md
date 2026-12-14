# Bidirectional global routes and visitor access

[简体中文](NETWORK-TRACES.md) · English

Global Network traces both directions of a selected direct link. By default it uses TCP and each destination Agent’s inbound port. The four China networks keep their one-way traces from a monitoring node to a carrier target. A fresh installation starts with an empty selection. Scheduling, public egress tracing and both visitor hop views are off by default. Upgrades preserve existing selections, probes, schedules and published host lists.

## Inspect a link on the global map

In the admin view, use **All nodes** (全网) for the backbone or **Single source** (单源) for the direct links of one source. Click a line or destination, or search for both endpoints above the map. Search also works for nodes without coordinates. Choose a specific host when several share a city. The globe and region shortcuts move the camera. Changing the time range or refreshing keeps the current view. Only regions with visible points have shortcuts.

When you open Global Network, the globe centers on the default source and keeps the full backbone visible. The visitor view selects from published sources only. If the source has no coordinates, the globe uses the visible nodes to frame the map. Press Play to start a tour. After dragging the globe, choose **Reset view** (复位视野) to return to the current source, selected route or region.

A thicker solid line highlights the selected link. Its color, latency and loss follow the selected host, address family and protocol. The city alert ring still covers other hosts in that city. A gray circle with a horizontal bar marks an observed outage. One backbone line can represent multiple connections. Hover over it to check how many were affected.

**MTR** means the host pair has retained route history. A separate blue **MTR** badge appears next to the city on the single-source map, in hover cards and in the destination list when either IPv4 or IPv6 has history. Each peer appears once in the MTR menu. Choose a peer and switch families in the history view. For a shared city, the badge covers any peer with records until you select a specific host. Retention determines the available history independently of the latency window. A configured link with no recorded rounds has no marker.

Change either endpoint in the detail header. If the destination can serve as a source, select the double arrow between them to reverse the view of the same round. Switching to a third source keeps the destination and the current tab when available. Choose a different destination or time window if the new source has no matching data. Close details to return to the single-source map. Select **全网** or play to return to the backbone. For latency, histogram and bandwidth views, change the observation family and protocol above the chart.

The **China ISP observation points** switch (中国四网观测点) in the upper right of the admin map starts off. Turn it on to see the current source’s paths to the four China networks. Managed hosts in the same cities stay visible when you turn it off. The switch affects only the current view. Probes and history collection continue unchanged.

When the current source has grouped alerts, use the bell in the toolbar to inspect them, focus on a group or add it to a comparison. In the admin view, pin a trend, histogram or speed test and open **Pinned comparisons** (固定对比). On phones, use the ranking icon to browse regions and nodes.

## Review route changes on the calendar

In **China networks** (中国四网), select a map arc, a route label in the matrix or **路由追踪** in the chart panel. Global **双向路由** and one-way China traces share the link panel beside the map. On narrow screens the panel covers the map. Both maps stay within one screen while you scroll through the records. In China networks, collapse the panel to keep your selection, pick more links and choose **Trends** (趋势) to compare them. Search the destination menu by city or carrier. Choose **延迟与丢包** to return to the charts or **直方图** to see the admin histogram.

1. Select the calendar icon beside the capture time. Dates use the browser’s local time. Blue dots mark records, gold diamonds mark observed path changes and red dots mark collection issues. Dates without records are disabled.
2. Select a day to see capture times, protocols, latency and changes. Selecting a round updates the path and RTT plot below. Use **只看变动** to see changes across the month. Use the month arrows to browse earlier retained history.
3. Select **回到最新** to follow the latest round. Closing the calendar preserves the selection. Expand a hop to inspect measurements. Authorized operators can correct its IP location inline or restore automatic geolocation.

The admin China view uses the collector’s route changes and checks for different transit carriers under the same label. Global history compares visible AS paths separately for each protocol and direction. Latency fluctuations, failed captures and reordered responses within a hop do not count as rerouting. Visitor calendars use only published AS information in the last 20 rounds and may differ from the admin view.

## Select links around one node

1. Open **Settings → Network and routing → Global Network** (系统设置 → 网络与路由 → 全球网络). Select a central node under 双向路由. From an individual link, use **全球网络 → 链路详情 → 双向路由 → 配置链路** to put that peer first.
2. Choose IPv4 or IPv6. Click a line on the globe to add a link and click again to remove it. Selected links stay solid and highlighted. Only unselected, unavailable links use gray dashes. Click a node to change the center, or pick a host from the menu for a shared location. Use the peer list for missing or overlapping coordinates.
3. Search by name, IATA code or address. Select all applies only to eligible peers for the current node, family and filter. Selections persist across nodes and families. Review the full list under **全部已选**. To trace links around A only, keep A ↔ B and A ↔ C and remove B ↔ C. Reverse entries and probe protocols for the same pair and family share one selection. The estimate counts available directions. New hosts do not join automatically.
4. Leave scheduling off for manual traces or set an interval of 1–168 hours. The default is 24 hours. Select **保存双向路由**. If another admin updated the configuration, reload it and merge your edits.
5. In link details, choose **双向路由** between the histogram and bandwidth tabs. Select a timestamp and **IPv4** or **IPv6** in the top toolbar. Compare both directions side by side or switch between them in a narrow panel. Changing the address family loads its history. Select **追踪** to start a new round.

Candidates come from enabled direct probes between managed nodes. If the only targets are external, relayed or use another family, check the direct mesh under 探测目标. Each originating Agent needs the network probe module and a trace backend for that family. Both Agents must be online and out of maintenance. When only one direction has a usable origin and ingress, that direction can still collect a result.

The server checks for due links every 30 seconds. A newly scheduled link without history runs on the next available pass. At most four pairs run concurrently, with two pairs per node. Manual and scheduled traces share the latest sample time. Turning off the schedule preserves manual access. Deselecting a link stops tracing and withdraws public access to its details. Admin history remains subject to retention. Hop limit, probes per hop and retention follow the China trace settings.

## Choose a protocol and ports for one link

Expand the arrow on the right of a peer row or an entry in **全部已选**. Choose **TCP, UDP or ICMP**, select the link and save. Both directions share one protocol. IPv4 and IPv6 have independent settings. Changes to unselected links stay in the current draft.

| Setting | Behavior |
|---|---|
| Center port | The destination port for the return path to the center |
| Peer port | The destination port for the forward path to the peer |
| TCP / UDP | Set either port to 1–65535. A blank field follows that Agent’s advertised or listening port at collection time. |
| ICMP | Both fields are disabled. No port is sent. Switching back to TCP or UDP restores the saved values. |
| Reset | Switch to TCP and clear both overrides. |

With port 33434 on A and 33435 on B, A → B targets 33435 and B → A targets 33434. Changing the center keeps each port with its host. These choices apply to manual and scheduled traces for this link only. They leave listeners, mesh probes and China traces unchanged.

The built-in tracer checks Agent capabilities by address family. Older Agents can keep using TCP. UDP and ICMP require an Agent that supports the protocol and has the required socket permissions. The UI marks links that support only one direction. History records the protocol and destination used for each round. Earlier records use TCP. The public view shows the protocol and masked route without port numbers.

## Trace back to a NAT egress

Choose the NAT or private node as the center, select IPv4 and turn on **反向路由追踪使用公网出口**. Review the updated directions and save. The option applies to one host, even with no links selected. For a NAT node A and peer B, enabling it for A directs B → A toward A's public IPv4 egress. A → B still follows B's configuration. Switching the displayed origin only swaps the views. IPv6, China traces, normal probes, port mappings and access controls are unchanged.

The gateway first uses the public IPv4 address of the current authenticated control connection. If the control connection uses IPv6, the Agent opens a separate IPv4 mTLS probe to the configured HostMoon gateway at collection time. The gateway must accept IPv4 and see the actual TCP source address. A successful observation can be reused for one minute within the same control session. Settings previews and history queries never start a probe. If no verified public address is available, the affected direction is unavailable and the other can still run.

TCP and UDP use the link’s override for that host, then its advertised port, then its listener port. Public egress mode falls back to 443 if all are absent. ICMP uses the address alone. A reply from the public egress does not establish reachability of the private host. With multiple uplinks or a layer 4 proxy, the path to the gateway can use a different egress from the path to a peer. Disabling the option restores ingress targeting. Historical records keep their original endpoint type.

## Read the results

Blue shows the forward path and green shows the return path. Both charts share the same latency scale. The top right of the card shows the lowest RTT among destination replies. 出口 marks a trace to a public egress.

Solid dots show the lowest mean RTT among addresses that replied at each TTL. Solid lines connect consecutive measurements. Hollow dots on a dashed line show estimates interpolated by hop number between the nearest measurements on either side of a gap. Hover over a hollow dot to see the estimate. A short mark along the bottom indicates a missing value without measurements on both sides. Estimates appear only in the chart. Hop details and statistics use the original records.

A dashed connector and an ellipsis mark a gap in the path. Consecutive timeouts share one marker with a hop count. Consecutive hops with the same city, AS and tier share one row showing the last responding hop’s RTT. An orange dot indicates unanswered probes in the group. A fork marks multiple replies at one TTL. Expand a node to inspect TTLs and addresses. Visitors see only sanitized data.

AS numbers use amber for **Premium** hops such as AS9929 and AS10099, and blue for **Direct** hops such as AS4837 and AS4808. The color describes the individual hop. Hover over a direction icon for path information or the timestamp to compare both directions in that round.

- **Ingress and egress.** The default target is the peer's advertised ingress and mapped port for the selected family. Egress is the source address observed by the gateway for that family. Missing observations appear as unknown. Check both the local listener and external port mapping.
- **Private addresses and native IPv6.** When no mapping is advertised, a private address is used only if an existing direct probe already targets that host in that direction. For an external NAT path, check the host’s mapped address and port. If only private IPv4 is registered and no explicit mapping is set, a native IPv6 endpoint can be used when the only public IPv6 interface address matches the Agent’s control connection and the actual IPv6 listener matches the local port. Reachability still depends on the network.
- **Responses.** TCP accepts a completed or refused connection. UDP accepts a reply from the target or a port-unreachable response from the destination. ICMP requires a matching Echo Reply. Reaching the destination alone does not establish application health. Later hops can respond even if an earlier hop was silent. Multiple addresses at one TTL represent distinct replies.
- **Differences.** The RTT difference is reverse RTT minus forward RTT. Both values measure round trips. The comparison aligns the observed AS sequences to the same direction and skips unknown segments. Matching sequences cannot establish exact hop symmetry.
- **History.** Both directions are stored together. Changing the selected source swaps the views and preserves each measured TTL order. Global and China history are separate. Deleting either host removes the associated global link selections and history.

## Publish to visitors

In **Settings → Public portal** (系统设置 → 游客面板自定义), enable network monitoring and review the two source lists. Set 中国四网逐跳路由 and 全球网络逐跳路由 independently. Global traces also require published mesh links, a peer allowed by the existing policy and an explicitly selected trace link. Publish and check the visitor preview.

Visitors can switch between the backbone and single-source views, search public aliases and choose a destination. They can swap endpoints only when the peer is also a published source. The China ISP switch appears only for sources with published China targets. The MTR badge requires a published direct link with retained history. Turning off global hop details hides the badge and history controls. Visitors can switch families in the link panel if both are published and have records.

Visitors can read the most recent 20 rounds. Global results use the selected public source as the origin. China traces match the current TCP target, address family, address and port. ICMP cells reuse the corresponding TCP trace only at the same address. Historical records without a port must match the target ID and address and have been collected since the target's last update. Early versions sometimes recorded a TCP trace under the ID of an earlier ICMP target. The server accepts that ID only if both targets are still enabled, match on source, address, city, carrier and family, and have not changed since collection. Disabling hop details preserves existing sanitized carrier summaries, map waypoints and latency charts.

The server filters all hop data before returning HTTP or MCP responses. IPv4 shows only the first two octets, such as `198.51.*.*`. IPv6 shows only the first 32 bits, such as `2001:db8:*:*:*:*:*:*`. Private, shared and invalid addresses are hidden. Matching prefixes can represent different routers. Responses omit raw hostnames, full addresses, internal IDs, free-form errors and reverse DNS. Visitors cannot trigger collection.
<!-- hm:if mcp -->

[See MCP permissions and arguments](MCP-GUIDE.en.md#network-monitoring-and-diagnostics)
<!-- hm:end -->
