# Build options

[简体中文](MODULES.md) · English

Run `make modules` to list available modules and dependencies.

- `core` provides host monitoring, traffic billing, alerts, command execution and file transfers. All builds include it.
<!-- hm:if network -->
- `network` monitors global routes and four major Chinese networks, traces routes and tests bandwidth.
<!-- hm:end -->
<!-- hm:if webssh -->
- `webssh` adds a browser terminal and file manager.
<!-- hm:end -->
<!-- hm:if mcp -->
- `mcp` provides the [MCP server and event stream](MCP-GUIDE.en.md).
<!-- hm:end -->

## Examples

- `make release` builds all modules in `dist/`.
- `make release MODULES=none` builds only `core`.
<!-- hm:if network -->
- `make release MODULES=network` builds only `core` and `network`.
<!-- hm:end -->
<!-- hm:if webssh -->
- `make release WITHOUT=webssh` excludes the browser terminal and file manager.
<!-- hm:end -->

Separate module names with commas. `MODULES` includes required dependencies. `WITHOUT` also excludes modules that depend on the ones you remove. For custom builds, use `dist/` and `deploy/` from the same directory under `.build/`.

## Switching modules

[Back up your data](DEPLOYMENT.en.md#upgrade-and-recovery) first. The installation profile and local policy still limit host permissions. If you see `migration_required`, disable and clean up the affected resources in the old version before migrating manually.
