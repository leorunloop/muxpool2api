import type { VueWrapper } from '@vue/test-utils'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, describe, expect, it } from 'vitest'
import { nextTick } from 'vue'
import Select from '@/components/ui/select/index.vue'

const mounted: VueWrapper[] = []

afterEach(() => {
  while (mounted.length > 0)
    mounted.pop()!.unmount()
  document.body.innerHTML = ''
})

function mountSelect(props: Record<string, unknown> = {}) {
  const wrapper = mount(Select, {
    attachTo: document.body,
    props: {
      modelValue: '',
      options: [],
      ...props,
    },
  })
  mounted.push(wrapper)
  return wrapper
}

async function openSelect(wrapper: VueWrapper) {
  await wrapper.get('[role="combobox"]').trigger('keydown', { key: 'ArrowDown' })
  await flushPromises()
  await nextTick()
}

function findOption(text: string): HTMLElement {
  const option = Array.from(document.body.querySelectorAll<HTMLElement>('[role="option"]'))
    .find(item => item.textContent?.includes(text))
  expect(option).toBeTruthy()
  return option!
}

async function clickOption(wrapper: VueWrapper, text: string) {
  await openSelect(wrapper)
  findOption(text).click()
  await flushPromises()
  await nextTick()
}

describe('ui/select', () => {
  it('空字符串选项可渲染并选中，回传空字符串', async () => {
    const wrapper = mountSelect({
      modelValue: 'cn',
      options: [
        { value: '', label: '全部' },
        { value: 'cn', label: '国内' },
      ],
    })

    await nextTick()
    await flushPromises()
    expect(wrapper.get('[role="combobox"]').text()).toContain('国内')
    await clickOption(wrapper, '全部')
    expect(wrapper.emitted('update:modelValue')).toBeTruthy()
    expect(wrapper.emitted('update:modelValue')!.at(-1)).toEqual([''])
  })

  it('number 类型选项切换后回传 number', async () => {
    const wrapper = mountSelect({
      modelValue: 10,
      options: [
        { value: 10, label: '10 条 / 页' },
        { value: 20, label: '20 条 / 页' },
      ],
    })

    await clickOption(wrapper, '20 条 / 页')
    const emitted = wrapper.emitted('update:modelValue')!.at(-1)![0]
    expect(emitted).toBe(20)
    expect(typeof emitted).toBe('number')
  })

  it('disabled、ariaLabel 与 id 透传到触发器', () => {
    const wrapper = mountSelect({
      disabled: true,
      ariaLabel: '选择出口',
      id: 'realm-select',
      options: [
        { value: 'cn', label: '国内' },
      ],
    })

    const trigger = wrapper.get('[role="combobox"]')
    expect(trigger.attributes('aria-label')).toBe('选择出口')
    expect(trigger.attributes('id')).toBe('realm-select')
    expect(trigger.attributes('disabled')).toBeDefined()
  })
})
