# 按需构建

简体中文 · [English](MODULES.en.md)

运行 `make modules` 查看可用模块和依赖。

- `core` 主机监控、流量计费、告警、命令执行和文件传输，始终保留。
<!-- hm:if network -->
- `network` 全球网络、中国四网、路由追踪和带宽测试。
<!-- hm:end -->
<!-- hm:if webssh -->
- `webssh` 浏览器终端和文件管理。
<!-- hm:end -->
<!-- hm:if mcp -->
- `mcp` [MCP 服务与事件订阅](MCP-GUIDE.md)。
<!-- hm:end -->

## 构建示例

- `make release` 构建全部模块，输出到 `dist/`。
- `make release MODULES=none` 仅保留 `core`。
<!-- hm:if network -->
- `make release MODULES=network` 仅构建 `core` 和 `network`。
<!-- hm:end -->
<!-- hm:if webssh -->
- `make release WITHOUT=webssh` 排除浏览器终端和文件管理。
<!-- hm:end -->

多个名称用逗号分隔。`MODULES` 自动补齐依赖，`WITHOUT` 同时排除依赖该模块的功能。裁剪后请使用 `.build/` 下同一目录中的 `dist/` 和 `deploy/`。

## 切换模块

切换前请[备份数据](DEPLOYMENT.md#升级与恢复)。节点权限仍受安装模式和本地策略限制。遇到 `migration_required`，先在旧版停用并清理相关资源，再手动迁移。
