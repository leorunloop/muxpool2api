/**
 * 设置表单契约的唯一入口：按领域拆到 payload/*，此文件只做汇总导出，
 * 调用方继续 `@/features/settings/payload` 即可，避免一次性大改。
 */
export * from './payload/automation'
export * from './payload/channels'
export * from './payload/protocol'
export * from './payload/routing'
export * from './payload/shared'
export * from './payload/updates'
