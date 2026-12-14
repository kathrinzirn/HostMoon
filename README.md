# HostMoon

English · [简体中文](README.zh-CN.md)

Self-hosted network and host monitoring for Linux and macOS.

<!-- hm:if network -->
- Compare latency, packet loss and jitter across regions and four major Chinese networks. [Trace both directions of selected links](docs/NETWORK-TRACES.en.md) and test bandwidth.
<!-- hm:end -->
- Track CPU, memory, disk usage and traffic. Set alerts and share a read-only status page.
<!-- hm:if webssh -->
- Open terminals and manage files in your browser with WebSSH.
<!-- hm:end -->
<!-- hm:if mcp -->
- Query metrics and manage hosts through [MCP](docs/MCP-GUIDE.en.md).
<!-- hm:end -->

## Quick start

Requires Go 1.26.12, Node.js 24 and npm.

```sh
make release
./dist/hostmoon-server --data-dir "$HOME/.local/share/hostmoon" \
  --verify-agents --agent-listen 127.0.0.1:18444
```

Find your initial credentials in `~/.local/share/hostmoon/bootstrap-admin.txt` and change the password after signing in.

[Deployment and upgrades](docs/DEPLOYMENT.en.md) · [Build options](docs/MODULES.en.md)

[Coding agent guide](docs/AGENT-GUIDE.md)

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
