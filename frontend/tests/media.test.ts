import { describe, expect, it } from 'vitest'
import {
  formatMediaModelCredit,
  isMediaTaskActive,
  mediaTaskStatusMeta,
  normalizeMediaConfig,
  normalizeMediaModels,
  normalizeMediaTasks,
} from '@/features/media/normalize'
import {
  buildMediaPatch,
  mediaFormFrom,
  mediaSignature,
  validateMediaSettings,
} from '@/features/media/payload'

describe('normalizeMediaConfig', () => {
  it('缺媒体段时回落后端默认值', () => {
    const config = normalizeMediaConfig({})
    expect(config.enabled).toBe(false)
    expect(config.realm).toBe('cn')
    expect(config.identity).toBe('desktop')
    expect(config.imageMaxPerMinute).toBe(6)
    expect(config.videoMaxSeconds).toBe(15)
    expect(config.videoConcurrency).toBe(3)
    expect(config.dailyCreditsPerKey).toBe(0)
    expect(config.realms).toEqual(['cn', 'intl'])
    expect(config.identities).toEqual(['desktop', 'cli'])
  })

  it('读取 media 段与只读选项', () => {
    const config = normalizeMediaConfig({
      media: {
        enabled: true,
        realm: 'intl',
        identity: 'cli',
        image_max_per_minute: 12,
        video_max_seconds: 10,
        video_concurrency: '2',
        daily_credits_per_key: 500,
      },
      media_realms: ['intl'],
      media_identities: ['cli'],
    })
    expect(config.enabled).toBe(true)
    expect(config.realm).toBe('intl')
    expect(config.videoConcurrency).toBe(2)
    expect(config.dailyCreditsPerKey).toBe(500)
    expect(config.realms).toEqual(['intl'])
  })
})

describe('normalizeMediaModels', () => {
  it('丢弃没有 id 的模型并解析视频约束', () => {
    const state = normalizeMediaModels({
      realm: 'intl',
      enabled: false,
      identity: 'desktop',
      models: [
        { name: '无 id' },
        {
          id: 'kling-video-v3',
          name: 'Kling',
          tags: ['text-to-video'],
          videoGeneration: {
            minSeconds: 3,
            maxSeconds: 15,
            resolutions: ['720P', '1080P'],
            aspectRatios: ['16:9'],
            maxPromptLength: 500,
          },
        },
      ],
    })
    expect(state.realm).toBe('intl')
    expect(state.enabled).toBe(false)
    expect(state.models).toHaveLength(1)
    const model = state.models[0]
    expect(model?.id).toBe('kling-video-v3')
    expect(model?.creditPerImage).toBeNull()
    expect(model?.videoGeneration?.minSeconds).toBe(3)
    expect(model?.videoGeneration?.resolutions).toEqual(['720P', '1080P'])
    expect(model?.videoGeneration?.maxPromptLength).toBe(500)
  })

  it('非数组 models 退化为空列表', () => {
    expect(normalizeMediaModels({ models: 'nope' }).models).toEqual([])
  })
})

describe('normalizeMediaTasks', () => {
  it('解析 epoch 秒与错误信息，丢弃无 id 任务', () => {
    const state = normalizeMediaTasks({
      tasks: [
        { status: 'failed' },
        {
          id: 'v-1',
          status: 'FAILED',
          model: 'kling-video-v3',
          seconds: 5,
          resolution: '768P',
          credit: 57,
          created_at: 1_700_000_000,
          url: '',
          error: { code: 'moderation', message: '内容审核未通过' },
        },
      ],
      stats: {
        total: 3,
        pending: 1,
        queue_depth: 2,
        concurrency: 3,
        by_status: { queued: 1 },
      },
    })
    expect(state.tasks).toHaveLength(1)
    const task = state.tasks[0]
    expect(task?.status).toBe('failed')
    expect(task?.resolution).toBe('768P')
    expect(task?.createdAt).toBe(1_700_000_000)
    expect(task?.error?.code).toBe('moderation')
    expect(state.stats.pending).toBe(1)
    expect(state.stats.queueDepth).toBe(2)
    expect(state.stats.byStatus).toEqual({ queued: 1 })
  })

  it('无统计时全部回落 0', () => {
    expect(normalizeMediaTasks({}).stats).toMatchObject({ total: 0, pending: 0, concurrency: 0 })
  })
})

describe('isMediaTaskActive & mediaTaskStatusMeta', () => {
  it('只把排队与生成中算进行中', () => {
    for (const status of [
      'queued',
      'pending',
      'in_progress',
      'running',
    ]) {
      expect(isMediaTaskActive(status)).toBe(true)
    }
    expect(isMediaTaskActive('completed')).toBe(false)
    expect(isMediaTaskActive('failed')).toBe(false)
  })

  it('failed + error.code=cancelled 识别为已取消而非失败', () => {
    expect(mediaTaskStatusMeta({
      status: 'failed',
      error: { code: 'cancelled', message: '' },
    }))
      .toEqual({ label: '已取消', tone: 'cancelled' })
    expect(mediaTaskStatusMeta({
      status: 'failed',
      error: { code: 'upstream_error', message: 'boom' },
    }))
      .toEqual({ label: '失败', tone: 'failed' })
  })
})

describe('formatMediaModelCredit', () => {
  it('覆盖生图实测/估算、多分辨率、参考素材价与未实测上界', () => {
    const img = normalizeMediaModels({
      models: [
        { id: 'img-1', creditPerImage: 5.71, creditPerImageMeasured: true },
      ],
    }).models[0]!
    expect(formatMediaModelCredit(img)).toEqual(['5.71 积分/张（实测）'])

    const vid = normalizeMediaModels({
      models: [
        {
          id: 'vid-1',
          creditsPerSecond: { '768P': 14.28, '2K': 22.86 },
          creditsPerSecondWithReference: { '768P': 28.57 },
        },
      ],
    }).models[0]!
    expect(formatMediaModelCredit(vid)).toEqual([
      '768P 14.28/秒 · 2K 22.86/秒',
      '带参考 768P 28.57/秒',
    ])

    const ceiling = normalizeMediaModels({
      models: [
        { id: 'vid-2', creditPerSecond: null, creditPerSecondCeiling: 26 },
      ],
    }).models[0]!
    expect(formatMediaModelCredit(ceiling)).toEqual(['≤ 26 积分/秒（上界）'])
  })
})

describe('validateMediaSettings', () => {
  const form = mediaFormFrom(normalizeMediaConfig({}))

  it('合法表单无错误', () => {
    expect(validateMediaSettings(form)).toEqual({})
  })

  it('整数区间与空值都拦下', () => {
    const errors = validateMediaSettings({
      ...form,
      imageMaxPerMinute: '',
      videoMaxSeconds: '0',
      videoConcurrency: '9',
      dailyCreditsPerKey: '-1',
    })
    expect(errors.image_max_per_minute).toContain('请填写')
    expect(errors.video_max_seconds).toBeDefined()
    expect(errors.video_concurrency).toBeDefined()
    expect(errors.daily_credits_per_key).toBeDefined()
  })

  it('小数不算整数', () => {
    const errors = validateMediaSettings({ ...form, imageMaxPerMinute: '6.5' })
    expect(errors.image_max_per_minute).toContain('整数')
  })
})

describe('buildMediaPatch', () => {
  const initial = mediaFormFrom(normalizeMediaConfig({}))

  it('无变化返回空对象（禁止空补丁）', () => {
    expect(buildMediaPatch(initial, { ...initial })).toEqual({})
    expect(mediaSignature({ ...initial })).toBe(mediaSignature(initial))
  })

  it('所有改动包在 media 段里，不回传只读字段', () => {
    const patch = buildMediaPatch(initial, {
      ...initial,
      enabled: true,
      realm: 'intl',
      videoMaxSeconds: '10',
      dailyCreditsPerKey: '500',
    })
    expect(patch).toEqual({
      media: {
        enabled: true,
        realm: 'intl',
        video_max_seconds: 10,
        daily_credits_per_key: 500,
      },
    })
    expect(JSON.stringify(patch)).not.toContain('realms')
    expect(JSON.stringify(patch)).not.toContain('identities')
  })

  it('数字字段转成 number 而不是字符串', () => {
    const patch = buildMediaPatch(initial, { ...initial, videoConcurrency: '5' })
    expect(patch).toEqual({
      media: { video_concurrency: 5 },
    })
  })
})
