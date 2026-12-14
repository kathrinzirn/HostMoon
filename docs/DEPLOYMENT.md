# 部署与升级

简体中文 · [English](DEPLOYMENT.en.md)

本机运行见[快速开始](../README.zh-CN.md#快速开始)。以下示例在 Linux 上使用 Docker Compose。

## Docker Compose

首次部署先创建数据目录。升级时沿用原目录，容器用户 `10001` 需要读写权限。

```sh
sudo install -d -m 0700 -o 10001 -g 10001 /var/lib/hostmoon
```

将示例域名换成实际地址，在项目根目录执行。
<!-- hm:if mcp -->
启用 MCP 时，先将 `HOSTMOON_MCP_URL` 设为对外地址，例如 `https://ops.example.com/mcp`。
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

首次登录信息见 `$HOSTMOON_HOST_DATA_DIR/bootstrap-admin.txt`。

## 接入节点

按 [Nginx 示例](../deploy/nginx/hostmoon.conf) 配置 HTTPS。管理端和只读状态页分别监听本机 `18930` 和 `18932`。Agent 使用 `18444/tcp`，须直连或通过四层代理透传 mTLS。

在管理端添加主机，在目标节点运行生成的安装命令。只采集监控数据可选 `monitor-only`。安装后确认节点在线且采样时间持续更新。

## 网络与隐私

<!-- hm:if network -->
- 在 **系统设置 → 网络与路由 → 中国四网** 按城市名称或 IATA 添加城市，为每条线路填写域名或 IP 和 TCP 端口。默认不提供目标，空白线路跳过。保存后选择观测节点并应用。
- 修改或移除线路后，重新应用到对应节点。未提供的线路不会显示连线。
- 在 **系统设置 → 网络与路由 → 全球网络** 选择纳管直连链路。[双向追踪与游客展示](NETWORK-TRACES.md)默认关闭，先核对 NAT 入口和出口，再按需启用。
- 启用外部路由标注后，所选服务商会收到路由地址。
<!-- hm:end -->
- 自动定位默认关闭。设置 `HOSTMOON_GEOIP_PROVIDERS` 后，所选服务商会收到节点公网 IP。
<!-- hm:if mcp -->
- [MCP](MCP-GUIDE.md) 默认监听本机 `18931`。只信任实际反向代理地址，按示例用真实 TLS 协商结果覆盖转发头。
<!-- hm:end -->

## 升级与恢复

1. 保留旧版本和配置。停写后备份整个数据目录，包括证书、密钥和历史数据。
2. 一起更新服务端和配套的 Agent 安装包。确认节点重连、采样正常，再分批升级节点。
3. 回滚时恢复旧版本和配置。若数据格式不兼容，先停写并保存现有数据，再恢复匹配的备份。

### 应急登录

以下命令在容器内执行。原生部署请替换数据目录。

- 访问策略误锁时，运行 `hostmoon-server access rollback --data-dir /var/lib/hostmoon`。
- 忘记密码时，运行 `hostmoon-server access reset-password --data-dir /var/lib/hostmoon`。旧会话将失效，新密码写入 `bootstrap-admin.txt`。
