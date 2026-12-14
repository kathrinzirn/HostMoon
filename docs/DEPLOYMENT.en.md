# Deployment and upgrades

[简体中文](DEPLOYMENT.md) · English

For a local setup, see [Quick start](../README.md#quick-start). This guide uses Docker Compose on Linux.

## Docker Compose

Create the data directory on first install. For upgrades, reuse the existing directory. Container user `10001` needs read and write access.

```sh
sudo install -d -m 0700 -o 10001 -g 10001 /var/lib/hostmoon
```

Replace the example domains and run these commands from the project root.
<!-- hm:if mcp -->
If you use MCP, first set `HOSTMOON_MCP_URL` to the external endpoint, such as `https://ops.example.com/mcp`.
<!-- hm:end -->

```sh
make release
(cd dist && sha256sum -c FILES.sha256)

export HOSTMOON_HOST_DATA_DIR=/var/lib/hostmoon
export HOSTMOON_CONTROL_URL=https://ops.example.com
export HOSTMOON_AGENT_ADDR=panel.example.com:18444
export HOSTMOON_SERVER_SANS=panel.example.com,ops.example.com,127.0.0.1,localhost
docker compose -f deploy/docker/docker-compose.yml up -d --build
```

Find the initial credentials in `$HOSTMOON_HOST_DATA_DIR/bootstrap-admin.txt`.

## Connect a host

Configure HTTPS using the [Nginx example](../deploy/nginx/hostmoon.conf). The admin console and read-only status page listen on local ports `18930` and `18932`. Agents connect over mTLS on `18444/tcp` directly or through a TCP proxy with TLS passthrough.

Add a host in the console and run the generated install command on the host. Choose `monitor-only` for metrics collection only. Confirm the host is online and new samples are arriving.

## Network and privacy

<!-- hm:if network -->
- Open **Settings → Network and routing → China’s four networks** (系统设置 → 网络与路由 → 中国四网). Add cities by name or IATA code. Enter a hostname or IP and a TCP port for each carrier and city you want to monitor. No targets are supplied by default. Save, select a monitoring host and apply.
- Reapply the template to each affected host after changing or removing targets. Unconfigured routes are hidden on the map.
- Select managed direct links under **Settings → Network and routing → Global Network**. [Bidirectional tracing and visitor access](NETWORK-TRACES.en.md) start disabled. Check NAT ingress and egress before enabling them.
- External route annotation sends hop addresses to your chosen provider.
<!-- hm:end -->
- Automatic geolocation is off by default. Enabling it with `HOSTMOON_GEOIP_PROVIDERS` sends host public IPs to the selected providers.
<!-- hm:if mcp -->
- [MCP](MCP-GUIDE.en.md) listens on local port `18931` by default. Trust only your reverse proxies and have them overwrite forwarded TLS headers with the negotiated values, as in the Nginx example.
<!-- hm:end -->

## Upgrade and recovery

1. Keep the old release and configuration. Pause writes and back up the entire data directory, including certificates, keys and historical data.
2. Update the server and its matching Agent packages together. Once hosts reconnect and metrics resume, upgrade the Agents in batches.
3. To roll back, restore the previous release and configuration. If data formats differ, pause writes and save the current data before restoring a compatible backup.

### Recover access

Run these commands inside the container. For native installations, substitute your data directory.

- Locked out by an access policy? Run `hostmoon-server access rollback --data-dir /var/lib/hostmoon`.
- Forgot your password? Run `hostmoon-server access reset-password --data-dir /var/lib/hostmoon`. This revokes existing sessions and writes the new password to `bootstrap-admin.txt`.
