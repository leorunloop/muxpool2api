import { mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { h } from 'vue'
import DataTable from '@/components/common/data-table/index.vue'
import DataTableSortTh from '@/components/common/data-table/sort-th.vue'

describe('dataTable', () => {
  it('渲染语义 table、colgroup、表头与行插槽', () => {
    const wrapper = mount(DataTable, {
      props: { minWidth: 900, ariaLabel: '演示表格' },
      slots: {
        colgroup: () => h('col', { style: 'width: 40%' }),
        head: () => h('th', { scope: 'col' }, '名称'),
        default: () => h('tr', [
          h('td', '第一行'),
        ]),
        footer: () => h('span', '合计 1 条'),
      },
    })

    const table = wrapper.get('table.mp-table')
    expect(table.attributes('style')).toContain('min-width: 900px')
    expect(wrapper.get('.mp-table-scroll').attributes('aria-label')).toBe('演示表格')
    expect(wrapper.findAll('colgroup col')).toHaveLength(1)
    expect(wrapper.get('thead th').text()).toBe('名称')
    expect(wrapper.get('tbody tr td').text()).toBe('第一行')
    expect(wrapper.get('tfoot').text()).toContain('合计 1 条')
  })

  it('loading / error / empty 走统一占位态并支持插槽覆盖', async () => {
    const loading = mount(DataTable, {
      props: { loading: true },
    })
    expect(loading.find('table').exists()).toBe(false)
    expect(loading.get('.mp-table-state.is-loading').text()).toContain('加载中')

    await loading.setProps({ loading: false, error: '网络错误' })
    expect(loading.get('.mp-table-state.is-error').text()).toContain('网络错误')

    await loading.setProps({ error: null, empty: true, emptyText: '没有记录' })
    expect(loading.get('.mp-table-state.is-empty').text()).toBe('没有记录')

    const slotted = mount(DataTable, {
      props: { empty: true },
      slots: {
        empty: () => h('strong', '自定义空态'),
      },
    })
    expect(slotted.get('.mp-table-state.is-empty').text()).toBe('自定义空态')
  })

  it('density=compact 与默认密度切换类名', () => {
    expect(mount(DataTable).get('table').classes()).not.toContain('is-compact')
    expect(mount(DataTable, {
      props: { density: 'compact' },
    }).get('table').classes()).toContain('is-compact')
  })
})

describe('dataTableSortTh', () => {
  it('未激活时 aria-sort=none，点击抛 sort', async () => {
    const wrapper = mount(DataTableSortTh, {
      slots: {
        default: () => '今日用量',
      },
    })
    expect(wrapper.attributes('aria-sort')).toBe('none')
    expect(wrapper.get('button').text()).toContain('今日用量')

    await wrapper.get('button').trigger('click')
    expect(wrapper.emitted('sort')).toHaveLength(1)
  })

  it('激活后按方向输出 aria-sort 与高亮类', async () => {
    const wrapper = mount(DataTableSortTh, {
      props: { active: true, direction: 'asc' },
      slots: {
        default: () => '积分',
      },
    })
    expect(wrapper.attributes('aria-sort')).toBe('ascending')
    expect(wrapper.classes()).toContain('is-active')

    await wrapper.setProps({ direction: 'desc' })
    expect(wrapper.attributes('aria-sort')).toBe('descending')
  })
})
