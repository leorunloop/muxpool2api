# Changelog

## v1.0.0

- **首个独立发布版本**：Go 1.27（`CGO_ENABLED=0`）单二进制后端，内嵌 Vue 3 + TypeScript 管理控制台，支持本机、Docker 与 OpenWrt 部署。
- **6 大上游渠道与自动池**：支持 WorkBuddy（国际版 / 国内版）、CodeArts、QuWork、Trae 与豆包工作（DoubaoWork），提供全局 `auto` 号池、临期积分优先调度、独立代理槽、会话亲和与凭据 AES-256-GCM 静态加密。
- **统一协议出口**：提供 OpenAI `Chat Completions`、`Responses`、`Models`、`Images`、`Videos` 与可选 Anthropic `Messages` 接口。
- **控制台与客户端生态**：独立登录页（`/login`）、独立 **「密钥」** 权限管理、**「智能体」** 一键配置（Claude Code / Codex / OpenCode / DSH / Crush / ZCode）、用量与积分统计、每日自动任务。
