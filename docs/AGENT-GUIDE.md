# HostMoon guide for coding agents

You are the coding agent. `hostmoon-agent` is the process on a monitored host. Paths below start at the repository root.

[Project notes](#project-notes) · [Deployment runbook](#deployment-runbook)

## Project notes

### Establish the task boundary

Run in the checkout you will edit. In a source archive, skip Git and record the archive identifier.

```sh
git status --short --branch
git rev-parse HEAD
go version
node --version
npm --version
make modules
```

Record the requested outcome, affected callers, data that must survive, and whether the task includes deployment. Keep unrelated changes intact. Run `make modules` with the same selection as the intended build. Capture both outputs, `Server` and `Agent`. The second can be shorter. For a running installation, compare with `dist/BUILD.txt` and the live system information. A version string alone cannot identify a build.

### Pick the shortest source path

| Symptom or change | Start here | Evidence to collect |
|---|---|---|
| Page shows an old value | `web/src/App.tsx` → owning page → `web/src/api.ts` → `internal/server/api/server.go` | Match the actual URL, caller, response field and cache behavior. Follow the handler into `internal/server/domain/` before changing the UI. |
| Option saved but ineffective | `internal/server/domain/service.go` → `internal/server/agentgw/gateway.go` → `cmd/hostmoon-agent/main.go` | Compare desired and applied versions, digest, local policy and the affected worker's output. |
| Missing monitoring points | `internal/agent/collector/` → `cmd/hostmoon-agent/main.go` → `internal/server/agentgw/` → `internal/server/storage/metrics.go` | Pin the host ID, timestamp range, units and sampling interval. Check receipt, queued writes, committed points and the queried time range separately. |
| Traffic totals disagree | `ComputeBillingSummary` in `internal/server/storage/billing.go` → `internal/server/storage/billing_minutes.go` | Fix the billing window and direction. Check counter resets and incomplete intervals. Separate recorded minutes from boundary estimates. |
| An alert never arrived | `EvaluateHostMetrics` in `internal/server/alerting/engine.go` → `internal/server/alerting/outbox.go` | Follow the incident, queued notification and channel delivery attempt. Check existing receipts before sending anything again. |
| Command timed out | `ExecAdhoc` in `internal/server/domain/service.go` → `internal/server/scheduler/scheduler.go` → `internal/agent/executor/` | Retain the run ID and idempotency key. Inspect attempts and reconcile a missing receipt before retrying a side effect. |
| Public page differs from admin | `PublicHandler` → `internal/server/domain/public_and_migrate.go` → `web/src/portals/` | Compare the published projection and public IDs. Never serialize an internal host, address or hostname into a visitor response. |
| Page missing from a build | `modules/<name>/module.json` → sibling ownership lists → `tools/hmbuild/{selection,source}.go` | Inspect the exported files and embedded assets for the same selection. Check navigation, lazy imports, handlers and startup hooks together. |

`cmd/hostmoon-server/main.go` wires storage, services, the gateway, the scheduler and HTTP listeners. Check `cmd/hostmoon-server/modules.go` for optional hooks. The server embeds the Vite output under `internal/server/webembed/dist/`. Run `make server` after UI changes. A successful bare Go build can still fail `webembed.Validate` at startup.

### Trace a change across boundaries

1. Follow the typed field from `pkg/model/` through the service and storage. Keep defaults for older rows explicit. For partial updates test omission, an explicit zero or false, and clearing a collection.
2. For node settings, follow `pushHostConfigAsync` → `buildDesiredConfigForHost` → `DesiredConfigMsg` in `pkg/protocol/protocol.go` → `applyDesiredConfig` → `recordReportedConfig`. Compare `desired_config_version` with `applied_config_version`. Check what the installation profile and local policy allow. Even with a matching applied version, inspect the relevant listener or worker error.
3. Separate metadata (`hostmoon.db`) from time series (`metrics/`) and trust material (`pki/`) under the data directory. Preserve host and target IDs. For migrations compare a fixed, closed time window before and after, then look for fresh samples under the original IDs.
<!-- hm:if webssh -->

For a browser terminal failure, trace `web/src/components/webssh/useWebSSH.tsx` → `internal/server/api/web_ssh.go` → `internal/server/domain/web_ssh.go`. Distinguish session creation, transport negotiation, terminal I/O and file transfers. Check session ownership before reconnecting. Do not close another user's session to test recovery.
<!-- hm:end -->
<!-- hm:if network -->

#### Worked case · four-network targets

- Start in `web/src/pages/SettingsPage.tsx` → `web/src/pages/settings/ChinaTargetsPage.tsx`. The editor and `pkg/geo/` share `pkg/geo/china_cities.json`. A city in the catalog has no endpoint until one is configured.
- The editor reads `/api/v1/settings/network-probe`. Trace `PatchNetworkProbeSettings` in `internal/server/domain/network_targets.go` and `internal/server/storage/meta_network.go`. An absent `china_isp_targets` keeps the template. An empty array saves an empty template. An older installation can have active per-host targets and no saved template.
- For a requested import, map each TCP target’s `address_family`, `target_addr` and `target_port` to `family`, `address` and `tcp_port`. Group by `(iata, isp, family)`. Compare addresses and ports across sources. Report conflicts instead of choosing a source silently. Submit only `iata, isp, family, address, tcp_port`. Read back the normalized template. Leave the ICMP switch unchanged.
- Saving the template alone does not apply it. Explicit application runs `chinaTemplateChanges` in `internal/server/domain/probe_schedule.go` and may remove previously managed targets. For a template-only task, compare target rows and host config versions and stop there.
- For missing points, trace `cmd/hostmoon-agent/net_schedule.go` → `internal/server/agentgw/network.go` → `internal/server/storage/net_storage.go`. Verify the target is enabled and supported. An ACK can precede a disk write. Distinguish unconfigured, unsampled and failed lines. Compare single and batch series for the same source, family and time window.
<!-- hm:end -->
<!-- hm:if mcp -->

#### Keep UI and MCP outcomes aligned

Look up the operation in [the tool guide](MCP-GUIDE.en.md). Inspect `tools/list` with the intended caller. Follow `internal/server/api/mcp.go` → `internal/server/mcp/server.go` (`buildAllTools`, `callTool`, `dispatchTool`) → the tool handler → the shared service. Reuse an existing action when it covers the outcome. Keep schema, implementation and both tool guides in sync.

Verify a permitted call and a denied call. Check write permissions inside mixed tools, `Authorize` for each host and `AuthorizeGlobal` for global actions. A host- or tag-restricted admin cannot perform a global write. Inspect `SanitizeAuditArgs` in `internal/server/mcp/audit.go` before adding inputs. Never include credentials or raw session material in output.
<!-- hm:if network -->

For the example above, read `system_info_query.geo_catalog` and `system_settings_manage.get_network_probe_settings`. Compare `network_probe_manage.list` against the template. `set_network_probe_settings` requires unrestricted `admin_full`. `network_probe_manage.apply_china_isp` is a separate per-source operation.
<!-- hm:end -->
<!-- hm:end -->

### Decide what to run

- Run `make check` for the selected tree. It builds the web UI, verifies Go modules, runs vet and compiles the packages. Inspect the Makefile and available tests before claiming test coverage. A source export can omit test files and test targets.
- For module changes, check an included and an excluded build. Use `make check MODULES=none` for the core case. Check module ownership lists and standalone `hm:if` / `hm:end` markers. In a Git checkout the exporter takes paths from the index and bytes from the working tree. Include new paths in the index before export.
- For packaging, set `out` to a new directory path outside the checkout. Run `make source OUT="$out"` and check the result in that directory. Use [build options](MODULES.en.md) to resolve the exact selection. Never patch generated bundles or include site data.

Return the changed paths, selected modules, observed result, tests actually run, and any unverified behavior. Report commit, remote ref, deployment and live checks separately when in scope.

## Deployment runbook

### 1. Resolve the requested operation

| Task | Stop when |
|---|---|
| Build or package | You have checked the artifacts and recorded the output root. Do not touch a live installation. |
| Fresh install | The intended instance is healthy, the real entry point serves the build and the requested feature works. |
| Upgrade | The new build serves the same data, the expected hosts reconnect and new samples arrive. Upgrading installed node processes is a separate action. |
| Rollback | The prior build and matching configuration are serving compatible data. Report any write interval at risk. |

Resolve the target host, OS/architecture, source revision, selected modules, runtime, persistent directory, public URLs and allowed interruption. Use the existing service definition for upgrades. Record the old image ID or binary hash, mount sources, version, module lists, online hosts, latest sample times and active sessions. If the target or data path is ambiguous, finish local checks and stop before cutover. Never echo secrets, complete environment dumps or bootstrap credentials.

### 2. Build once and identify the exact artifacts

From a clean build checkout use Go 1.26.12, Node.js 24 and npm. Repeat the same [module selection](MODULES.en.md) on all three commands. Check inherited `EDITION`, `MODULES`, `WITHOUT` and `VERSION` first. The commands below use the checkout defaults when those variables are unset.

```sh
set -eu
make modules
make check
make release
```

Use the directory printed as `Output:` by a successful release. If the release produces root `dist/` with no such line, stay at the checkout root. Run the following blocks from that release root. `OUT` is only for `make source`. Never pair a filtered `dist/` with the original `deploy/` or rebuild inside a live mount.

```sh
set -eu
test -f deploy/docker/docker-compose.yml
(
  cd dist
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum -c FILES.sha256
    sha256sum -c SHA256SUMS
  else
    shasum -a 256 -c FILES.sha256
    shasum -a 256 -c SHA256SUMS
  fi
  cat BUILD.txt AGENT_MODULES
)
```

Compare the revision and both module lists with the requested build. A source archive can report `source archive`. In that case carry the archive checksum through to deployment. `FILES.sha256` covers the release. `AGENT_MODULES` binds the version and node module list to the digest of `SHA256SUMS`. Expect four node binaries across Linux/macOS and amd64/arm64. On a mismatch, rebuild the complete release. Do not edit the manifests to make them pass.

For a local start check, use the build machine's native binary and unused loopback ports. This block starts a disposable instance and stops only that process. It creates a separate data directory. After diagnosis remove only the generated smoke directory, which contains temporary credentials.

```sh
(
  set -eu
  ./dist/hostmoon-server version
  ./dist/hostmoon-server modules
  work=$(mktemp -d "${TMPDIR:-/tmp}/hostmoon-smoke.XXXXXXXX")
  printf 'smoke_dir=%s\n' "$work"
  env -i PATH="$PATH" HOME="$work" HOSTMOON_MCP_LISTEN=127.0.0.1:28931 \
    ./dist/hostmoon-server --verify-agents --bin-dir "$PWD/dist" \
    --data-dir "$work/data" --agent-listen 127.0.0.1:28444 \
    --admin-listen 127.0.0.1:28930 --public-listen 127.0.0.1:28932 \
    >"$work/server.log" 2>&1 &
  pid=$!
  trap 'kill -TERM "$pid" 2>/dev/null || true; wait "$pid" || true' EXIT
  ports="28930 28932"
  if grep -Eq '^server_modules=([^,]+,)*mcp(,|$)' dist/BUILD.txt; then
    ports="$ports 28931"
  fi
  for port in $ports; do
    retries=30
    until curl -fsS --max-time 2 "http://127.0.0.1:$port/healthz" 2>/dev/null |
      grep -Eq '"status"[[:space:]]*:[[:space:]]*"ok"'; do
      kill -0 "$pid"
      retries=$((retries - 1))
      test "$retries" -gt 0
      sleep 1
    done
    printf 'healthy=%s\n' "$port"
  done
  kill -0 "$pid"
  curl -fsS http://127.0.0.1:28930/ >"$work/index.html"
  grep -Eq '/assets/[^"]+\.js' "$work/index.html"
)
```

### 3. Stage the selected runtime

Copy the matching `dist/` and `deploy/` together to a new versioned directory. Recheck hashes on the destination. Retain the old directory, image or binary, service configuration and proxy settings. Before switching an existing installation, drain affected work, quiesce writers and take a consistent, recoverable copy of the full data directory including `hostmoon.db`, `metrics/` and `pki/`. Never run two control planes on the same writable data.

#### Linux Compose

Use the shipped [Compose file](../deploy/docker/docker-compose.yml) only if it matches the target topology. For custom installations preserve the site's mounts, listeners, project and service names. For the stock file supply these inputs in the same shell as the build and cutover.

- `COMPOSE_PROJECT_NAME` identifies the installation. Reuse it on upgrade. `HOSTMOON_VERSION` is a unique image tag for this build, independent of the compiled version.
- `HOSTMOON_HOST_DATA_DIR` must be an absolute persistent directory outside the release. Create it only on first install with mode `0700` for UID/GID `10001:10001`. On upgrade verify the existing database and permissions. An empty directory can silently initialize a different instance.
- `HOSTMOON_CONTROL_URL` is the external HTTPS origin for installation downloads. `HOSTMOON_AGENT_ADDR` is a reachable `host:port` for the mTLS gateway. Include the service names in `HOSTMOON_SERVER_SANS`. Replace all example domains.
<!-- hm:if mcp -->
- Export `HOSTMOON_MCP_URL` with the external `/mcp` URL. The [proxy example](../deploy/nginx/hostmoon.conf) routes this and `/events/stream` to the dedicated listener.
<!-- hm:end -->

```sh
set -eu
: "${HOSTMOON_HOST_DATA_DIR:?}" "${HOSTMOON_VERSION:?}" "${COMPOSE_PROJECT_NAME:?}"
: "${HOSTMOON_CONTROL_URL:?}" "${HOSTMOON_AGENT_ADDR:?}" "${HOSTMOON_SERVER_SANS:?}"
if grep -Eq '^server_modules=([^,]+,)*mcp(,|$)' dist/BUILD.txt; then
  : "${HOSTMOON_MCP_URL:?}"
  export HOSTMOON_MCP_URL
fi
export HOSTMOON_HOST_DATA_DIR HOSTMOON_VERSION COMPOSE_PROJECT_NAME
export HOSTMOON_CONTROL_URL HOSTMOON_AGENT_ADDR HOSTMOON_SERVER_SANS
export HOSTMOON_HOST_DIST_DIR="$PWD/dist"
test -d "$HOSTMOON_HOST_DATA_DIR"
docker compose -f deploy/docker/docker-compose.yml config -q
docker compose -f deploy/docker/docker-compose.yml build hostmoon-server
```

The file uses host networking. Check for port conflicts first. The Dockerfile reads `dist/` from its build context. The running service also mounts `HOSTMOON_HOST_DIST_DIR` read-only. Moving only the mount can leave the old server in the image. Save the new image ID before proceeding. Run the next block only when cutover is in scope, from the same directory and shell.

```sh
set -eu
docker compose -f deploy/docker/docker-compose.yml up -d --no-build hostmoon-server
docker inspect -f '{{.Image}} {{.State.Health.Status}} {{.RestartCount}}' hostmoon-server
docker exec hostmoon-server /usr/local/bin/hostmoon-server version
docker exec hostmoon-server /usr/local/bin/hostmoon-server modules
```

#### Native service

Use the target architecture. `dist/hostmoon-server` runs on the build platform. For a Linux target use `dist/hostmoon-server-linux-amd64` or `dist/hostmoon-server-linux-arm64` as appropriate. The [systemd example](../deploy/systemd/hostmoon-server.service) expects the executable at `/opt/hostmoon/hostmoon-server` and node packages at `/opt/hostmoon/dist`. Adapt `ExecStart` to the actual paths and URLs. Explicit flags override environment defaults. Keep `--verify-agents` enabled. Reload systemd if the unit changed, then restart the intended service.

### 4. Verify before declaring success

- Poll the actual listeners for a bounded startup interval. With the shipped defaults, GET `/healthz` on loopback ports `18930` and `18932` must return JSON with `status=ok`. For Compose wait for `healthy` and check for a rising restart count. Port `18444` carries the node mTLS connection.
<!-- hm:if mcp -->
- Also check `http://127.0.0.1:18931/healthz`. Use `system_info_query` with `action=system_info` or the authenticated system endpoint below to read the running build.
<!-- hm:end -->
- Compare `version`, `modules` and `agent_modules` from authenticated `GET /api/v1/system/info` with `BUILD.txt`. Compare the running image ID or executable hash as well. Fetch the real HTTPS page and open the changed feature. Check its lazy-loaded JS file if the UI looks stale.
- Check the four advertised checksums at the origin with the block below. If distribution changed, also hash the bytes downloaded through the external bootstrap URL. Confirm fresh samples and a fixed historical time range using the same host IDs as before.

```sh
set -eu
while read -r expected file; do
  actual=$(curl -fsS --max-time 15 "http://127.0.0.1:18930/bootstrap/bin/$file.sha256")
  test "$actual" = "$expected  $file"
  printf 'matched=%s\n' "$file"
done < dist/SHA256SUMS
```

If node upgrades are requested, start with one eligible host. Verify its reported version, modules, heartbeat and new measurements before continuing. Do not force a retry on `migration_required`. Resolve retained resources on the original version first. For `deferred`, check active sessions and transfers. After an upgrade request, verify `online_confirmed` and the live host state before retrying.

### 5. Recover or hand off

If startup, identity or data checks fail, pause the rollout. Check the selected release root, bind mounts, service user and logs. If rollback is needed, restore the previous image or binary, the matching distribution and launch settings. If the data format changed, stop writes and preserve the current data before restoring a compatible backup. Never overwrite newer writes silently. `access rollback` only restores an access policy. Repeat the live checks after recovery.

For an agent handoff, fill in this record from observations. Leave an unobserved value as `null` and record the reason under `gaps`. A restart receipt alone cannot fill `running_build`. Omit credentials and private endpoints.

```json
{
  "source_revision": null,
  "release_root": null,
  "manifest_sha256": null,
  "target": null,
  "previous_build": null,
  "running_build": null,
  "health": null,
  "feature_check": null,
  "hosts_online_before": null,
  "hosts_online_after": null,
  "fresh_samples": null,
  "rollback_location": null,
  "gaps": []
}
```
