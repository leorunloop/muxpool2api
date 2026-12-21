import { describe, expect, it } from 'vitest'
import {
  normalizeProtocolSettings,
  normalizeRoutingSettings,
} from '@/features/settings/normalize'
import {
  buildIdentityVersionsPatch,
  buildProtocolPatch,
  buildRoutingPatch,
  identityVersionErrors,
  parseQuotaScanModels,
  protocolErrors,
  protocolFormFrom,
  routingErrors,
  routingFormFrom,
  utf8Bytes,
} from '@/features/settings/payload'

describe('设置 · 路由与护栏归一化', () => {
  it('缺字段时给出保守默认值', () => {
    const settings = normalizeRoutingSettings({})
    expect(settings.limits.reserve_credits.global).toBe(0)
    expect(settings.limits.reserve_credits.intl).toBeNull()
    expect(settings.limits.expiring_window_days.global).toBe(7)
    expect(settings.accountMaxConcurrent).toBe(0)
    expect(settings.accountMaxConcurrentMax).toBe(10)
    expect(settings.restrictionHoldSeconds).toBe(1800)
    expect(settings.maxPayloadMb).toBeNull()
    expect(settings.upstream.headerTimeoutSeconds).toBe(120)
    expect(settings.upstream.idleTimeoutSeconds).toBe(300)
    expect(settings.usage.hourKeepHours).toBe(48)
    expect(settings.usage.dayKeepDays).toBe(32)
    expect(settings.switches.windowProbe).toBe(true)
    expect(settings.switches.globalExpiringFirst).toBe(false)
    expect(settings.quotaScanModels).toEqual([])
    expect(settings.quotaScans).toEqual([])
  })

  it('保留 null 与 0 的区别，并丢弃 0 占用的统计', () => {
    const settings = normalizeRoutingSettings({
      limits: {
        daily_token_limit: { global: 100, intl: null, cn: 0 },
      },
      account_inflight: { aaaa1111: 2, bbbb2222: 0 },
      restriction_holds: { cccc3333: 600 },
      quota_scans: [
        {
          uid: 'aaaaaaaa-bbbb-cccc',
          model: 'x',
          last_scan: 12.5,
          due_in: 30,
        },
      ],
    })
    expect(settings.limits.daily_token_limit).toEqual({ global: 100, intl: null, cn: 0 })
    expect(settings.accountInflight).toEqual({ aaaa1111: 2 })
    expect(settings.restrictionHolds).toEqual({ cccc3333: 600 })
    expect(settings.quotaScans[0]).toMatchObject({
      uid8: 'aaaaaaaa',
      model: 'x',
      lastScan: 12.5,
      dueIn: 30,
    })
  })
})

describe('设置 · 路由表单提交', () => {
  const base = routingFormFrom(normalizeRoutingSettings({}))

  it('留空的国际版/国内版提交为 null，0 提交为 0', () => {
    const form = structuredClone(base)
    form.limits.daily_token_limit.global = '120'
    form.limits.daily_token_limit.intl = ''
    form.limits.daily_token_limit.cn = '0'
    const patch = buildRoutingPatch(form, base)
    expect(patch.limits).toMatchObject({
      daily_token_limit: { global: 120, intl: null, cn: 0 },
    })
  })

  it('max_payload_mb 只在改了合法值时出现', () => {
    const untouched = structuredClone(base)
    expect(buildRoutingPatch(untouched, base)).not.toHaveProperty('max_payload_mb')

    const changed = structuredClone(base)
    changed.maxPayloadMb = '24'
    expect(buildRoutingPatch(changed, base).max_payload_mb).toBe(24)

    const cleared = structuredClone(base)
    cleared.maxPayloadMb = '   '
    expect(buildRoutingPatch(cleared, base)).not.toHaveProperty('max_payload_mb')
  })

  it('布尔开关与巡检模型随补丁提交', () => {
    const form = structuredClone(base)
    form.switches.globalExpiringFirst = true
    form.quotaScanModelsText = ' a \n b, a ,, c '
    const patch = buildRoutingPatch(form, base)
    expect(patch.global_expiring_first).toBe(true)
    expect(patch.quota_scan_models).toEqual(['a', 'b', 'c'])
    expect(patch).not.toHaveProperty('identity_versions')
  })

  it('拦截负值、越界并发与非法请求体上限', () => {
    const form = structuredClone(base)
    form.limits.daily_credit_limit.global = '-1'
    form.accountMaxConcurrent = '11'
    form.maxPayloadMb = '0'
    form.upstream.headerTimeoutSeconds = '0'
    form.usage.dayKeepDays = '999'
    const errors = routingErrors(form)
    expect(errors['limits.daily_credit_limit.global']).toBeTruthy()
    expect(errors.account_max_concurrent).toBeTruthy()
    expect(errors.max_payload_mb).toBeTruthy()
    expect(errors['upstream.header_timeout_seconds']).toBeTruthy()
    expect(errors['usage.day_keep_days']).toBeTruthy()
  })

  it('巡检模型解析会去重、去空并限制到 200 项', () => {
    expect(parseQuotaScanModels(' a , a\nb\n\n')).toEqual(['a', 'b'])
    const many = Array.from({ length: 260 }, (_, index) => `m${index}`).join('\n')
    expect(parseQuotaScanModels(many)).toHaveLength(200)
  })
})

describe('设置 · 协议与身份', () => {
  it('缺字段时的协议默认值与产品列表', () => {
    const settings = normalizeProtocolSettings({})
    expect(settings.switches.modelsOnlyAvailable).toBe(false)
    expect(settings.prompt.mode).toBe('passthrough')
    expect(settings.privateData).toBe('auto')
    expect(settings.autoSwitchProduct).toBe(false)
    expect(settings.autoSwitchProducts).toEqual(['workbuddy', 'vscode', 'cli'])
    expect(settings.identityVersionDefaults.desktop_intl).toBe('')
  })

  it('身份版本优先取 identity.versions，产品过滤未知项', () => {
    const settings = normalizeProtocolSettings({
      identity: {
        private_data: 'false',
        versions: { cli: '2.0.1' },
      },
      identity_version_defaults: { cli: '1.0.0' },
      auto_switch_products: ['workbuddy', 'wechat'],
      prompt: { mode: 'append', file: 'x.txt', text: 'hello' },
    })
    expect(settings.identityVersions.cli).toBe('2.0.1')
    expect(settings.identityVersionDefaults.cli).toBe('1.0.0')
    expect(settings.autoSwitchProducts).toEqual(['workbuddy'])
    expect(settings.privateData).toBe('false')
    expect(settings.prompt.mode).toBe('append')
  })

  it('常规保存不携带身份版本与面板密码', () => {
    const form = protocolFormFrom(normalizeProtocolSettings({}))
    form.switches.enableAnthropicMessages = true
    form.promptMode = 'custom'
    form.promptText = ' SYSTEM '
    form.autoSwitchProducts = ['vscode']
    form.privateData = 'true'
    const patch = buildProtocolPatch(form)
    expect(patch.enable_anthropic_messages).toBe(true)
    expect(patch.prompt).toEqual({ mode: 'custom', file: '', text: ' SYSTEM ' })
    expect(patch.auto_switch_products).toEqual(['vscode'])
    expect(patch.identity).toEqual({ private_data: 'true' })
    expect(patch).not.toHaveProperty('identity_versions')
    expect(patch).not.toHaveProperty('panel_password')
  })

  it('透传模式只提交 mode', () => {
    const form = protocolFormFrom(normalizeProtocolSettings({
      prompt: { mode: 'passthrough', text: 'ignored' },
    }))
    expect(buildProtocolPatch(form).prompt).toEqual({ mode: 'passthrough' })
  })

  it('身份版本保存携带密码并 trim', () => {
    const patch = buildIdentityVersionsPatch({ desktop_intl: ' 5.8.4 ', cli: '' } as never, ' pw ')
    expect(patch.identity_versions).toMatchObject({ desktop_intl: '5.8.4', cli: '' })
    expect(patch.panel_password).toBe(' pw ')
  })

  it('版本号格式与非 ASCII / 超长会被拦下', () => {
    expect(identityVersionErrors({ desktop_intl: '', cli: 'bad value' } as never)).toHaveProperty('cli')
    expect(identityVersionErrors({
      desktop_intl: '5.8.4',
      cli: 'a'.repeat(65),
    } as never)).toHaveProperty('cli')
    expect(identityVersionErrors({ desktop_intl: '5.8.4', cli: '2.0-beta_1' } as never)).toEqual({})
  })

  it('提示词超过 64 KB 报字节错误', () => {
    const form = protocolFormFrom(normalizeProtocolSettings({}))
    form.promptMode = 'custom'
    form.promptText = '啊'.repeat(22000)
    expect(utf8Bytes(form.promptText)).toBeGreaterThan(64 * 1024)
    expect(protocolErrors(form)['prompt.text']).toBeTruthy()
  })
})
