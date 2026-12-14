# HostMoon

[English](README.md) · 简体中文

自托管的网络与主机监控平台，支持 Linux 和 macOS。

<!-- hm:if network -->
- 对比全球节点和中国四网的延迟、丢包与抖动，[按链路追踪双向路由](docs/NETWORK-TRACES.md)，测试带宽。
<!-- hm:end -->
- 监控 CPU、内存、磁盘和流量，设置告警，分享只读状态页。
<!-- hm:if webssh -->
- 通过 WebSSH 打开终端、管理文件。
<!-- hm:end -->
<!-- hm:if mcp -->
- 通过 [MCP](docs/MCP-GUIDE.md) 查询监控数据、管理节点。
<!-- hm:end -->

## 快速开始

需要 Go 1.26.12、Node.js 24 和 npm。

```sh
make release
./dist/hostmoon-server --data-dir "$HOME/.local/share/hostmoon" \
  --verify-agents --agent-listen 127.0.0.1:18444
```

初始账号和密码见 `~/.local/share/hostmoon/bootstrap-admin.txt`。首次登录后请修改密码。

[部署与升级](docs/DEPLOYMENT.md) · [按需构建](docs/MODULES.md)

[编码 Agent 指南（英文）](docs/AGENT-GUIDE.md)

## License

```
Copyright (C) 2026 by kathrinzirn <https://github.com/kathrinzirn>

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU General Public License as published by
the Free Software Foundation, version 3 only.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU General Public License for more details.

You should have received a copy of the GNU General Public License
along with this program.  If not, see <https://www.gnu.org/licenses/>.
```
