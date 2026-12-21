import type { VueWrapper } from '@vue/test-utils'
import type { AccountCreditsDetail } from '@/api/channels/pool'
import type { NormalizedAccount } from '@/features/accounts/types'
import { QueryClient, VueQueryPlugin } from '@tanstack/vue-query'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { queryKeys } from '@/api/queryKeys'
import PolicyDialog from '@/components/account-pool/policy-dialog/index.vue'
import QuotaDrawer from '@/components/account-pool/quota-drawer/index.vue'
import RowInspector from '@/components/account-pool/row-inspector/index.vue'
import codeartsRaw from '@/features/accounts/__fixtures__/codearts.json'
import quworkRaw from '@/features/accounts/__fixtures__/quwork.json'
import traeRaw from '@/features/accounts/__fixtures__/trae.json'
import workbuddyCnRaw from '@/features/accounts/__fixtures__/workbuddy-cn.json'
import workbuddyIntlRaw from '@/features/accounts/__fixtures__/workbuddy-intl.json'
import { normalizeCodeartsAccount } from '@/features/accounts/adapters/codearts'
import { normalizeDoubaoworkAccount } from '@/features/accounts/adapters/doubaowork'
import { normalizeQuworkAccount } from '@/features/accounts/adapters/quwork'
import { getChannelAdapter } from '@/features/accounts/adapters/registry'
import { normalizeTraeAccount } from '@/features/accounts/adapters/trae'
import { normalizeWorkbuddyAccount } from '@/features/accounts/adapters/workbuddy'
import { codeartsPayload } from './fixtures/accounts'

const mocks = vi.hoisted(() => ({
  exportAccountsDocument: vi.fn(),
  fetchAccountCreditsDetail: vi.fn(),
  fetchAccountsCredits: vi.fn(),
  fetchProxySlots: vi.fn(),
  fetchModels: vi.fn(),
  downloadJson: vi.fn(),
}))

vi.mock('@/api/channels/pool', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/channels/pool')>()
  return {
    ...actual,
    exportAccountsDocument: mocks.exportAccountsDocument,
    fetchAccountCreditsDetail: mocks.fetchAccountCreditsDetail,
    fetchAccountsCredits: mocks.fetchAccountsCredits,
    fetchProxySlots: mocks.fetchProxySlots,
  }
})

vi.mock('@/lib/download', () => ({
  downloadJson: mocks.downloadJson,
}))

vi.mock('@/api/modules/models', async (importOriginal) => {
  const actual = await importOriginal<typeof import('@/api/modules/models')>()
  return {
    ...actual,
    fetchModels: mocks.fetchModels,
  }
})

vi.mock('@number-flow/vue', async () => {
  const { h } = await import('vue')
  return {
    default: (props: { value?: number }) => h(
      'span',
      { class: 'number-flow' },
      new Intl.NumberFormat('en-US', {
        minimumFractionDigits: 2,
        maximumFractionDigits: 2,
      }).format(Number(props.value ?? 0)),
    ),
  }
})

type Raw = Record<string, unknown>
interface DrawerOptions {
  detail?: AccountCreditsDetail
  models?: string[]
  busy?: boolean
}

const mounted: VueWrapper[] = []
const clients: QueryClient[] = []

function wbAccount(overrides: Raw = {}): NormalizedAccount {
  return normalizeWorkbuddyAccount({
    uid: 'u_drawer',
    nickname: '抽屉测试号',
    enabled: true,
    note: '原备注',
    product: 'cli',
    credits: {
      remain: 750.5,
      size: 1000,
      used: 249.5,
      packages: [],
    },
    ...overrides,
  }, 'workbuddy-cn')
}

function emptyDetail(uid: string, packages: AccountCreditsDetail['packages'] = []): AccountCreditsDetail {
  return {
    ok: true,
    uid,
    nickname: '抽屉测试号',
    realm: 'cn',
    total: null,
    remain: null,
    used: null,
    packages,
    error: '',
  }
}

function createQueryClient(account: NormalizedAccount, options: DrawerOptions = {}): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: {
      queries: { retry: false },
    },
  })
  clients.push(queryClient)
  if (account.channel === 'workbuddy-cn' || account.channel === 'workbuddy-intl') {
    queryClient.setQueryData(
      queryKeys.accounts.creditsDetail(account.uid),
      options.detail ?? emptyDetail(account.uid),
    )
  }
  queryClient.setQueryData(
    queryKeys.models.byChannel(account.channel),
    {
      data: (options.models ?? ['model-a', 'model-b']).map(id => ({ id })),
    },
  )
  queryClient.setQueryData(queryKeys.proxySlots, [])
  return queryClient
}

function mountDrawer(account: NormalizedAccount, options: DrawerOptions = {}) {
  const queryClient = createQueryClient(account, options)
  const adapter = getChannelAdapter(account.channel)!
  const wrapper = mount(QuotaDrawer, {
    props: {
      open: true,
      account,
      adapter,
      busy: options.busy ?? false,
    },
    global: {
      plugins: [
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
    },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  return { wrapper, queryClient, adapter }
}

function mountPolicyDialog(account: NormalizedAccount, options: DrawerOptions = {}) {
  const queryClient = createQueryClient(account, options)
  const adapter = getChannelAdapter(account.channel)!
  const wrapper = mount(PolicyDialog, {
    props: {
      open: true,
      account,
      adapter,
      busy: options.busy ?? false,
    },
    global: {
      plugins: [
        [
          VueQueryPlugin,
          { queryClient },
        ],
      ],
    },
    attachTo: document.body,
  })
  mounted.push(wrapper)
  return { wrapper, queryClient, adapter }
}

function bodyText(): string {
  return (document.body.textContent ?? '').replace(/\s+/g, ' ').trim()
}

function unmountLast(): void {
  mounted.pop()!.unmount()
  document.body.innerHTML = ''
}

function buttonsByText(label: string): HTMLButtonElement[] {
  return Array.from(document.body.querySelectorAll<HTMLButtonElement>('button'))
    .filter(button => (button.textContent ?? '').replace(/\s+/g, ' ').trim() === label)
}

beforeEach(() => {
  mocks.exportAccountsDocument.mockReset()
  mocks.exportAccountsDocument.mockResolvedValue({
    accounts: [
      { uid: 'u_drawer' },
    ],
  })
  mocks.fetchAccountCreditsDetail.mockReset()
  mocks.fetchAccountCreditsDetail.mockResolvedValue(emptyDetail('u_drawer'))
  mocks.fetchAccountsCredits.mockReset()
  mocks.fetchAccountsCredits.mockResolvedValue({ ok: true })
  mocks.fetchProxySlots.mockReset()
  mocks.fetchProxySlots.mockResolvedValue([])
  mocks.fetchModels.mockReset()
  mocks.fetchModels.mockResolvedValue({ data: [] })
  mocks.downloadJson.mockReset()
})

afterEach(() => {
  while (mounted.length > 0)
    mounted.pop()!.unmount()
  while (clients.length > 0)
    clients.pop()!.clear()
  document.body.innerHTML = ''
})

describe('账号概览抽屉：纯只读额度、诊断与资源包聚合', () => {
  it('资源包按包名汇总构成，不平铺碎片流水且不重复渲染到期分布', async () => {
    const now = Date.now()
    const inDays = (days: number): string => new Date(now + days * 86_400_000).toISOString()
    const packages: AccountCreditsDetail['packages'] = [
      {
        name: 'Buddy AI个人国内运营裂变包',
        remain: 100,
        limit: 100,
        expireAt: inDays(12),
        used: 0,
        status: '',
      },
      {
        name: 'Buddy AI个人国内运营裂变包',
        remain: 12.61,
        limit: 100,
        expireAt: inDays(3),
        used: 87.39,
        status: '',
      },
      {
        name: 'Buddy AI个人国内运营裂变包',
        remain: 7,
        limit: 7,
        expireAt: inDays(5),
        used: 0,
        status: '',
      },
      {
        name: 'Buddy AI个人体验版',
        remain: 500,
        limit: 500,
        expireAt: '',
        used: 0,
        status: '',
      },
    ]
    const account = wbAccount()
    mountDrawer(account, {
      detail: emptyDetail(account.uid, packages),
    })
    await flushPromises()

    const list = document.body.querySelector<HTMLUListElement>('ul[aria-label="积分资源包"]')!
    expect(list.children).toHaveLength(2)
    const firstRow = list.children[0] as HTMLElement
    expect(firstRow.textContent?.replace(/\s+/g, ' ')).toContain('Buddy AI个人国内运营裂变包')
    expect(firstRow.textContent?.replace(/\s+/g, ' ')).toContain('3 笔')
    expect(firstRow.textContent?.replace(/\s+/g, ' ')).toContain('119.61 / 207.00')

    const secondRow = list.children[1] as HTMLElement
    expect(secondRow.textContent?.replace(/\s+/g, ' ')).toContain('Buddy AI个人体验版')
    expect(secondRow.textContent?.replace(/\s+/g, ' ')).toContain('长期有效')
    expect(secondRow.textContent?.replace(/\s+/g, ' ')).toContain('500.00 / 500.00')

    expect(document.body.querySelector('[data-testid="expiry-buckets"]')).toBeNull()
  })

  it('无资源包时不渲染资源包面板；存在报错或冷却时渲染运行诊断', async () => {
    const codearts = normalizeCodeartsAccount({
      ...codeartsPayload.accounts[0],
      cooling: false,
      reason: '',
    })
    mountDrawer({ ...codearts, packages: [] })
    await flushPromises()
    expect(document.body.querySelector('[data-testid="quota-packages"]')).toBeNull()
    expect(document.body.querySelector('[data-testid="account-diagnostics"]')).toBeNull()
    unmountLast()

    mountDrawer(wbAccount({
      lastError: 'upstream 429 rate limited',
      modelCooldowns: [
        { model: 'gpt-5', expiresAt: Math.floor(Date.now() / 1000) + 600 },
      ],
    }))
    await flushPromises()
    const diag = document.body.querySelector('[data-testid="account-diagnostics"]')!
    expect(diag).toBeTruthy()
    expect(diag.textContent).toContain('upstream 429 rate limited')
    expect(diag.textContent).toContain('gpt-5')
  })

  it('详情抽屉为纯只读概览（无 Tab 与底栏操作），六渠道均正常渲染', async () => {
    const accounts: NormalizedAccount[] = [
      normalizeWorkbuddyAccount(workbuddyCnRaw[0], 'workbuddy-cn'),
      normalizeWorkbuddyAccount(workbuddyIntlRaw[0], 'workbuddy-intl'),
      normalizeCodeartsAccount(codeartsRaw[0]),
      normalizeQuworkAccount(quworkRaw[0]),
      normalizeTraeAccount(traeRaw[0]),
      normalizeDoubaoworkAccount({
        uid: 'dw_drawer',
        name: '豆包工作测试号',
        disabled: false,
        note: '兼容性',
        quota: { remaining: 120, total: 300, used: 180 },
      }),
    ]
    expect(new Set(accounts.map(account => account.channel)).size).toBe(6)
    for (const account of accounts) {
      mountDrawer(account)
      await flushPromises()
      expect(document.body.querySelector('[data-testid="quota-summary"]'), account.channel).toBeTruthy()
      expect(document.body.querySelector('[role="tablist"]'), account.channel).toBeNull()
      expect(document.body.querySelector('footer'), account.channel).toBeNull()
      expect(buttonsByText('测试'), account.channel).toHaveLength(0)
      expect(buttonsByText('刷新凭证'), account.channel).toHaveLength(0)
      expect(buttonsByText('停用'), account.channel).toHaveLength(0)
      expect(buttonsByText('启用'), account.channel).toHaveLength(0)
      expect(buttonsByText('删除'), account.channel).toHaveLength(0)
      expect(buttonsByText('复制脱敏 JSON'), account.channel).toHaveLength(0)
      expect(bodyText(), account.channel).not.toContain('查看原文')
      expect(buttonsByText('刷新积分'), account.channel).toHaveLength(1)
      unmountLast()
    }
  })

  it('打通 CodeArts / QuWork / 豆包工作的资源包构成、运行摘要与只读签到状态', async () => {
    const ca = normalizeCodeartsAccount({
      uid: 'ca_breakdown',
      nickname: '研发B',
      credits: {
        remain: 850,
        amount: 1100,
        used: 250,
        end_date: '2027-01-31',
        package: '基础版',
        packages: [
          {
            code: 'basic',
            name: '基础套餐积分',
            amount: 1000,
            used: 250,
            remain: 750,
            end_date: '2027-01-31',
          },
          {
            code: 'bonus',
            name: '赠送积分',
            amount: 100,
            used: 0,
            remain: 100,
            end_date: '2027-01-31',
          },
        ],
      },
      active_concurrent: 1,
      max_concurrent: 3,
      models: 18,
      checkin: { ok: true, points: 10 },
    })
    mountDrawer(ca)
    await flushPromises()
    const caPacks = document.body.querySelector<HTMLUListElement>('ul[aria-label="积分资源包"]')!
    expect(caPacks.children).toHaveLength(2)
    expect(caPacks.textContent).toContain('基础套餐积分')
    expect(caPacks.textContent).toContain('赠送积分')
    const caRuntime = document.body.querySelector('[data-testid="account-runtime"]')!
    expect(caRuntime.textContent).toContain('1 / 3')
    expect(caRuntime.textContent).toContain('18 个')
    unmountLast()

    const qw = normalizeQuworkAccount(quworkRaw[0])
    mountDrawer(qw)
    await flushPromises()
    expect(document.body.querySelector('[role="progressbar"]')).toBeNull()
    const qwPacks = document.body.querySelector<HTMLUListElement>('ul[aria-label="积分资源包"]')!
    expect(qwPacks.children).toHaveLength(2)
    expect(qwPacks.textContent).toContain('限时积分')
    expect(qwPacks.textContent).toContain('永久积分')
    const qwRuntime = document.body.querySelector('[data-testid="account-runtime"]')!
    expect(qwRuntime.textContent).toContain('sk-abc-9f2e')
    unmountLast()

    const dw = normalizeDoubaoworkAccount({
      uid: 'dw_groups',
      name: '豆包测试',
      local_app_id: '497858',
      has_cookie: true,
      cookie_preview: 'sessionid=abc***',
      device_id: '741234567890123456',
      active: 0,
      quota: {
        remaining: 180,
        total: 300,
        used: 120,
        groups: [
          {
            name: '对话额度',
            total: 200,
            used: 100,
            end_time: 1800000000,
          },
          {
            name: '图像额度',
            total: 100,
            used: 20,
            end_time: 1800000000,
          },
        ],
      },
      checkin: { status: 'idle' },
    })
    mountDrawer(dw)
    await flushPromises()
    const dwPacks = document.body.querySelector<HTMLUListElement>('ul[aria-label="积分资源包"]')!
    expect(dwPacks.children).toHaveLength(2)
    expect(dwPacks.textContent).toContain('对话额度')
    expect(dwPacks.textContent).toContain('图像额度')
    const dwRuntime = document.body.querySelector('[data-testid="account-runtime"]')!
    expect(dwRuntime.textContent).toContain('sessionid=abc***')
    expect(dwRuntime.textContent).toContain('今日未签')
    expect(buttonsByText('立即签到')).toHaveLength(0)
    unmountLast()
  })
})

describe('更多操作菜单与独立调度策略弹窗', () => {
  it('更多操作菜单提供调度与策略和导出 JSON，且不再包含定时任务开关', async () => {
    const account = wbAccount()
    const adapter = getChannelAdapter(account.channel)!
    const wrapper = mount(RowInspector, {
      props: {
        account,
        open: true,
        adapter,
        actions: adapter.actions,
        pending: new Set<string>(),
      },
      attachTo: document.body,
    })
    mounted.push(wrapper)
    await flushPromises()

    expect(buttonsByText('调度与策略…')).toHaveLength(1)
    expect(buttonsByText('导出 JSON')).toHaveLength(1)
    expect(buttonsByText('定时任务')).toHaveLength(0)
    expect(buttonsByText('复制脱敏 JSON')).toHaveLength(0)

    buttonsByText('导出 JSON')[0]!.click()
    await flushPromises()
    expect(mocks.exportAccountsDocument).toHaveBeenCalledWith({
      realm: 'cn',
      uids: [account.uid],
    })
    expect(mocks.downloadJson).toHaveBeenCalledTimes(1)

    buttonsByText('调度与策略…')[0]!.click()
    await nextTick()
    expect(wrapper.emitted('openPolicy')?.[0]).toEqual([account])
    expect(wrapper.emitted('close')).toBeTruthy()
  })

  it('独立调度与策略弹窗支持禁用模型与权重切换，且不重复展示备注和定时任务', async () => {
    const account = wbAccount({
      weight: 1,
      disabledModels: ['model-a', 'model-b'],
    })
    const { wrapper } = mountPolicyDialog(account, {
      models: ['model-a', 'model-b', 'model-c'],
    })
    await flushPromises()

    expect(bodyText()).not.toContain('定时任务')
    expect(document.body.querySelector(`#note-${account.uid}`)).toBeNull()

    const tags = document.body.querySelector('[data-testid="disabled-model-tags"]')!
    expect(tags.querySelectorAll('button')).toHaveLength(2)
    tags.querySelector('button')!.click()
    await nextTick()
    expect(wrapper.emitted('save')?.at(-1)).toEqual([
      '/accounts/set',
      {
        uid: 'u_drawer',
        disabledModels: ['model-b'],
      },
      '禁用模型',
    ])

    buttonsByText('×3')[0]!.click()
    await nextTick()
    expect(wrapper.emitted('save')?.at(-1)).toEqual([
      '/accounts/set',
      { uid: account.uid, weight: 3 },
      '调度权重',
    ])
  })

  it('非 WorkBuddy 渠道同样开放调度权重与禁用模型，并提交到各自渠道接口', async () => {
    const traeAccount = normalizeTraeAccount({
      uid: 'trae_policy',
      nickname: '胡不式',
      enabled: true,
      status: 'ready',
      weight: 2,
      disabled_models: ['deepseek-r1'],
    })
    const { wrapper } = mountPolicyDialog(traeAccount, {
      models: ['deepseek-r1', 'doubao-seed-2.0-code'],
    })
    await flushPromises()

    expect(bodyText()).toContain('出口线路')
    expect(bodyText()).toContain('调度权重')
    expect(bodyText()).toContain('禁用模型')
    expect(bodyText()).not.toContain('出站身份')

    buttonsByText('×5')[0]!.click()
    await nextTick()
    expect(wrapper.emitted('save')?.at(-1)).toEqual([
      '/trae/accounts/weight',
      { uid: 'trae_policy', weight: 5 },
      '调度权重',
    ])

    const tags = document.body.querySelector('[data-testid="disabled-model-tags"]')!
    expect(tags.querySelectorAll('button')).toHaveLength(1)
    tags.querySelector('button')!.click()
    await nextTick()
    expect(wrapper.emitted('save')?.at(-1)).toEqual([
      '/trae/accounts/disabled-models',
      { uid: 'trae_policy', disabled_models: [] },
      '禁用模型',
    ])
  })
})
