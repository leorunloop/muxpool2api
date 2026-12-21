/**
 * 各渠道 `/overview` 与 `/accounts` 的真实字段形状（只保留断言用得到的字段）。
 * 字段取自 wb 后端 http_handler 与各渠道模块的序列化结果，不额外编造。
 */

export const workbuddyPayload = {
  stats: {
    total: 2,
    enabled: 1,
    healthy: 1,
    cooling: 0,
    disabled: 1,
    expired: 0,
    quotaTotal: 2000,
    quotaRemain: 1500,
  },
  accounts: [
    {
      uid: 'u_wb_1',
      nickname: 'WorkBuddy 一号',
      realm: 'cn',
      email: 'a@example.com',
      product: 'cli',
      source: 'oauth',
      enabled: true,
      inCooldown: false,
      updatedAt: 1_700_000_000,
      credits: {
        remain: 750,
        size: 1000,
        used: 250,
        packages: [
          {
            title: '基础套餐',
            limit: 1000,
            used: 250,
            remain: 750,
            days_left: 4,
            no_expiry: false,
            is_expired: false,
          },
        ],
      },
      checkin: { lastDate: '2026-12-12', streakDays: 3 },
    },
    {
      uid: 'u_wb_2',
      nickname: 'WorkBuddy 二号',
      realm: 'cn',
      product: 'workbuddy',
      enabled: false,
      reason: 'refresh_token 已失效',
      credits: {
        remain: 0,
        size: 1000,
        used: 1000,
        packages: [],
      },
    },
    {
      uid: 'u_wb_intl',
      nickname: 'WorkBuddy 国际站',
      realm: 'intl',
      enabled: true,
      credits: {
        remain: 500,
        size: 500,
        used: 0,
        packages: [],
      },
    },
  ],
}

export const codeartsPayload = {
  service: 'codearts',
  region: 'cn',
  online: true,
  stats: {
    total: 1,
    healthy: 0,
    disabled: 0,
    cooling: 1,
    credits: 100,
  },
  accounts: [
    {
      name: 'codearts-u***',
      uid: 'u_ca_1',
      nickname: 'dev-a',
      user_name: 'dev-a',
      default_model: 'snapcode',
      credits: {
        remain: 812.5,
        amount: 1000,
        used: 187.5,
        unit: 'credit',
        package: '基础版',
        end_date: '2027-01-31',
      },
      checkin: { date: '2026-12-12', ok: true, points: 10 },
      disabled: false,
      cooling: true,
      reason: '冷却 60s',
      expires_at: '2026-12-13T05:00:00',
      models: 42,
      proxy_slot: 'sg-1',
      tasks_enabled: true,
    },
  ],
  models: ['snapcode'],
}

export const quworkPayload = {
  service: 'quwork',
  region: 'cn',
  online: true,
  stats: {
    total: 1,
    healthy: 1,
    cooling: 0,
    disabled: 0,
    expired: 0,
    credits: 2140.5,
  },
  accounts: [
    {
      uid: 'qw-3f9a1c22b7d4',
      nickname: 'dev-b',
      username: 'devb',
      source: 'desktop',
      api_key_masked: 'sk-abc…9f2e',
      has_access_token: true,
      disabled: false,
      cooling: false,
      expired: false,
      tasks_enabled: true,
      expires_at: '2026-12-15 08:00',
      token_remaining: '3d 4h',
      credits: {
        remain: 2140.5,
        limited: 2000,
        permanent: 140.5,
        subscription: true,
        unit: 'points',
      },
      checkin: {
        date: '2026-12-12',
        ok: true,
        granted: true,
        points: 100,
        consecutive_days: 3,
      },
    },
  ],
  models: ['qw-1'],
}

export const traePayload = {
  service: 'trae',
  online: true,
  stats: {
    total: 2,
    enabled: 1,
    online: 1,
    disabled: 1,
  },
  accounts: [
    {
      uid: 'trae_1',
      nickname: 'trae-a',
      status: 'ready',
      disabled: false,
      online: true,
      models: ['trae-1'],
      expires_at: 1_790_000_000,
      fast_requests: { used: 3, limit: 10, window: '5h' },
    },
    {
      uid: 'trae_2',
      nickname: 'trae-b',
      status: 'no_token',
      disabled: false,
      online: false,
    },
  ],
  models: ['trae-1'],
}
