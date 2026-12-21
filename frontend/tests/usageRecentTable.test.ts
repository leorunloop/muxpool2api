import type { UsageRow } from '@/features/usage/types'
import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import UsageRecentTable from '@/components/usage/usage-recent-table/index.vue'

function row(overrides: Partial<UsageRow>): UsageRow {
  return {
    id: 'r1',
    at: 1_700_000_000,
    model: 'gpt-5.6-luna',
    realm: 'intl',
    outcome: 'completed',
    tokens: 2000,
    credit: 0,
    creditEstimated: false,
    costCny: null,
    latencyMs: 900,
    ...overrides,
  }
}

describe('usage recent table credit marker', () => {
  it('估算值以 ~ 标记并通过 title 说明来源；上游真实扣费无前缀与 title', () => {
    const wrapper = mount(UsageRecentTable, {
      props: {
        loading: false,
        error: null,
        rows: [
          row({ id: 'est', credit: 0.08, creditEstimated: true }),
          row({ id: 'up', credit: 5.5, creditEstimated: false }),
        ],
      },
    })

    const cells = wrapper.findAll('td.ux-credit')
    expect(cells).toHaveLength(2)
    expect(cells[0]!.text()).toBe('~0.08')
    expect(cells[0]!.text()).not.toContain('≈')
    expect(cells[0]!.attributes('title')).toContain('估算')
    expect(cells[1]!.text()).toBe('5.5')
    expect(cells[1]!.attributes('title')).toBeUndefined()
    expect(wrapper.text()).not.toContain('≈')
  })
})
