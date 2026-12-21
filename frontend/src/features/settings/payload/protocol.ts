import type { IdentityVersionKey, ProtocolSettings } from '../types'
import type { ProtocolFormState } from './shared'
import { AUTO_SWITCH_PRODUCTS, IDENTITY_VERSION_KEYS } from '../normalize'
import { isIdentityVersionValid, PROMPT_TEXT_LIMIT, utf8Bytes } from './shared'

// ------------------------------------------------------------------ 协议表单
export function protocolFormFrom(settings: ProtocolSettings): ProtocolFormState {
  return {
    switches: { ...settings.switches },
    promptMode: settings.prompt.mode,
    promptFile: settings.prompt.file,
    promptText: settings.prompt.text,
    autoSwitchProduct: settings.autoSwitchProduct,
    autoSwitchProducts: [...settings.autoSwitchProducts],
    privateData: settings.privateData,
  }
}

export function protocolSignature(form: ProtocolFormState): string {
  return JSON.stringify(form)
}

export function protocolErrors(form: ProtocolFormState): Record<string, string> {
  const errors: Record<string, string> = {}
  if (form.promptMode !== 'passthrough' && utf8Bytes(form.promptText) > PROMPT_TEXT_LIMIT) {
    errors['prompt.text'] = `提示词正文最多 64 KB（当前 ${utf8Bytes(form.promptText)} 字节）`
  }
  if (form.switches.enableAnthropicMessages === undefined) {
    errors.switches = '协议开关状态异常'
  }
  return errors
}

/** 常规保存：绝不带 identity_versions / panel_password。 */
export function buildProtocolPatch(form: ProtocolFormState): Record<string, unknown> {
  const patch: Record<string, unknown> = {
    enable_anthropic_messages: form.switches.enableAnthropicMessages,
    reasoning_effort_map: form.switches.reasoningEffortMap,
    filter_models_by_key: form.switches.filterModelsByKey,
    models_only_available: form.switches.modelsOnlyAvailable,
    local_web_tools: form.switches.localWebTools,
    prompt: form.promptMode === 'passthrough'
      ? { mode: 'passthrough' }
      : {
          mode: form.promptMode,
          file: form.promptFile.trim(),
          text: form.promptText,
        },
    auto_switch_product: form.autoSwitchProduct,
    auto_switch_products: [...form.autoSwitchProducts],
    identity: { private_data: form.privateData },
  }
  return patch
}

export function identityVersionErrors(versions: Record<IdentityVersionKey, string>): Record<string, string> {
  const errors: Record<string, string> = {}
  for (const key of IDENTITY_VERSION_KEYS) {
    const value = versions[key] ?? ''
    if (!isIdentityVersionValid(value)) {
      errors[key] = '只能使用字母、数字、点、下划线或连字符，且不超过 64 位'
    }
  }
  return errors
}

/** 版本伪装单独保存：后端要求同一次请求里带上当前面板密码。 */
export function buildIdentityVersionsPatch(
  versions: Record<IdentityVersionKey, string>,
  panelPassword: string,
): Record<string, unknown> {
  const clean: Record<string, string> = {}
  for (const key of IDENTITY_VERSION_KEYS) {
    clean[key] = (versions[key] ?? '').trim()
  }
  return {
    identity_versions: clean,
    panel_password: panelPassword,
  }
}

export function isKnownProduct(value: string): boolean {
  return (AUTO_SWITCH_PRODUCTS as readonly string[]).includes(value)
}
