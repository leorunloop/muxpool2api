import { describe, expect, it } from 'vitest'
import {
  clearPanelToken,
  clearRememberedPassword,
  getPanelToken,
  getRememberedPassword,
  resetPanelTokenForTests,
  setPanelToken,
  setRememberedPassword,
} from '@/api/session'

const KEY = 'muxpool2api:panel-token'

/**
 * 令牌默认落 sessionStorage（关标签页即退出）；
 * 仅在用户主动勾选“记住密码”时（persist=true）写入 localStorage 持久化会话。
 */
describe('面板令牌存储介质', () => {
  it('默认写入只进 sessionStorage，并清理旧的 localStorage 残留', () => {
    window.localStorage.setItem(KEY, 'old-local')
    setPanelToken('tok-session-1')

    expect(window.sessionStorage.getItem(KEY)).toBe('tok-session-1')
    expect(window.localStorage.getItem(KEY)).toBeNull()
  })

  it('新会话优先从 sessionStorage 读回令牌', () => {
    window.sessionStorage.setItem(KEY, 'tok-session-2')
    resetPanelTokenForTests()

    expect(getPanelToken()).toBe('tok-session-2')
  })

  it('勾选记住密码（persist=true）写入 localStorage 且新会话可读回', () => {
    setPanelToken('tok-local-1', true)

    expect(window.localStorage.getItem(KEY)).toBe('tok-local-1')
    expect(window.sessionStorage.getItem(KEY)).toBeNull()

    resetPanelTokenForTests()
    expect(getPanelToken()).toBe('tok-local-1')
  })

  it('清除令牌会同时清掉内存态、sessionStorage 与 localStorage', () => {
    setPanelToken('tok-local-2', true)
    window.sessionStorage.setItem(KEY, 'tok-session-3')
    clearPanelToken()

    expect(getPanelToken()).toBeNull()
    expect(window.sessionStorage.getItem(KEY)).toBeNull()
    expect(window.localStorage.getItem(KEY)).toBeNull()
  })

  it('记住密码支持读写与清除', () => {
    setRememberedPassword('secret-123!')
    expect(getRememberedPassword()).toBe('secret-123!')

    clearRememberedPassword()
    expect(getRememberedPassword()).toBe('')
  })
})
