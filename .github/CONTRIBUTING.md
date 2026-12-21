# Contributing to muxpool2api

## 开发与自查

提交 PR 前请在本地确认以下检查全部通过：

```bash
# 后端（Go 1.27，工具链由根目录 mise.toml 固定）
make -C backend lint
make -C backend test

# 前端（Vue 3 + TypeScript + pnpm）
cd frontend && pnpm typecheck && pnpm lint && pnpm test
```

## 提交规范

- **分支与粒度**：基于最新 `main` 提 PR，一个 PR 只解决一个明确问题。
- **Commit 标题**：采用 `<type>(<scope>): 简明描述`（如 `feat`、`fix`、`refactor`、`docs`、`chore`）。
- **测试隔离**：所有测试必须使用临时目录（`t.TempDir()` / `/tmp`），不要依赖或修改本地 `accounts/`、`usage/` 真实数据。
- **版本一致性**：涉及发版时，确保 `backend/internal/updater/version.go` 的 `Version`、`wrt/openwrt/muxpool2api/Makefile` 的 `PKG_VERSION` 与 Git tag 三者一致。
- **隐私安全**：禁止提交任何账号凭据、Cookie、API Key 或本机绝对路径。
