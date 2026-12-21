import type { AxiosRequestConfig } from 'axios'
import type { ChannelAdapter } from '@/features/accounts/adapters/base'
import { flushPromises, mount } from '@vue/test-utils'
import { AxiosHeaders } from 'axios'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { http } from '@/api/http'
import ImportDialog from '@/components/account-pool/import-dialog/index.vue'
import { emptyResult } from '@/features/accounts/adapters/base'

const adapter: ChannelAdapter = {
  id: 'trae',
  label: 'Trae',
  shortLabel: 'Trae',
  description: '测试用适配器',
  fetch: async () => emptyResult(null),
  actions: [],
  toolbar: [],
  imports: [
    {
      id: 'json',
      label: '导入 JSON',
      description: '粘贴数组',
      endpoint: '/trae/accounts/import',
      mode: 'json',
    },
    {
      id: 'token',
      label: '手动 Token',
      description: '粘贴 access_token',
      endpoint: '/trae/accounts/add',
      mode: 'secret',
      fields: [
        {
          key: 'access_token',
          label: 'Access Token',
          required: true,
          type: 'password',
        },
      ],
    },
    {
      id: 'oauth',
      label: '授权登录',
      description: '生成授权链接',
      endpoint: '/trae/accounts/oauth/start',
      mode: 'oauth',
      oauth: {
        pollEndpoint: '/trae/accounts/oauth/status',
        urlFields: ['authorization_url'],
        idFields: ['state'],
        doneValues: ['complete'],
        intervalMs: 1000,
      },
    },
  ],
  columns: ['account', 'status'],
  editable: {},
}

function mountDialog() {
  return mount(ImportDialog, {
    props: { open: true, adapter },
    attachTo: document.body,
  })
}

function tabButton(name: string): HTMLButtonElement | undefined {
  return [
    ...document.body.querySelectorAll('button'),
  ].find(button => button.textContent?.trim() === name)
}

beforeEach(() => {
  vi.useFakeTimers()
})

afterEach(() => {
  vi.useRealTimers()
  document.body.innerHTML = ''
})

describe('import-dialog：导入弹窗', () => {
  it('json 解析失败时给出可读提示，不发请求', async () => {
    const spy = vi.spyOn(http, 'request')
    mountDialog()
    await flushPromises()

    const textarea = document.body.querySelector('textarea')!
    textarea.value = '{ not json'
    textarea.dispatchEvent(new Event('input'))
    await flushPromises()

    tabButton('提交')!.click()
    await flushPromises()

    expect(document.body.textContent).toContain('JSON 解析失败')
    expect(spy).not.toHaveBeenCalled()
  })

  it('secret 模式校验必填项', async () => {
    const spy = vi.spyOn(http, 'request')
    mountDialog()
    await flushPromises()

    tabButton('手动 Token')!.click()
    await flushPromises()
    tabButton('提交')!.click()
    await flushPromises()

    expect(document.body.textContent).toContain('Access Token 不能为空')
    expect(spy).not.toHaveBeenCalled()
  })

  it('oauth 模式轮询到 complete 后回传成功并关闭', async () => {
    const calls: { url?: string, data?: unknown }[] = []
    vi.spyOn(http, 'request').mockImplementation(async (config: AxiosRequestConfig) => {
      calls.push({ url: config.url, data: config.data })
      const payload = (config.url ?? '').endsWith('/status')
        ? {
            status: 'complete',
            account: { uid: 'trae_9' },
          }
        : { authorization_url: 'https://trae.cn/auth?state=abc', state: 'abc' }
      return {
        data: payload,
        status: 200,
        statusText: 'OK',
        headers: new AxiosHeaders(),
        config,
      }
    })

    const wrapper = mountDialog()
    await flushPromises()

    tabButton('授权登录')!.click()
    await flushPromises()
    tabButton('生成授权链接')!.click()
    await flushPromises()

    expect(calls[0]?.url).toBe('/trae/accounts/oauth/start')
    expect(document.body.textContent).toContain('等待授权完成')

    vi.advanceTimersByTime(1000)
    await flushPromises()

    expect(calls[1]?.url).toBe('/trae/accounts/oauth/status')
    expect(calls[1]?.data).toEqual({ state: 'abc' })
    expect(wrapper.emitted('done')?.[0]).toEqual(['授权成功，账号已入池'])
  })
})
