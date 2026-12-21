import type { VueWrapper } from '@vue/test-utils'
import { flushPromises } from '@vue/test-utils'
import { expect } from 'vitest'
import { nextTick } from 'vue'

/**
 * 用键盘打开 ui/select，并在挂到 document.body 的弹层中点击指定文案的选项。
 * 原生 select 的 setValue 无法驱动 reka-ui，所以改为走真实的触发器交互。
 */
export async function chooseSelectOption(wrapper: VueWrapper, ariaLabel: string, optionText: string): Promise<void> {
  const trigger = wrapper.findAll('[role="combobox"]')
    .find(node => node.attributes('aria-label') === ariaLabel)
  expect(trigger, `找不到下拉框：${ariaLabel}`).toBeTruthy()

  await trigger!.trigger('keydown', { key: 'ArrowDown' })
  await flushPromises()
  await nextTick()

  const option = Array.from(document.body.querySelectorAll<HTMLElement>('[role="option"]'))
    .find(node => node.textContent?.trim() === optionText)
  expect(option, `找不到选项：${optionText}`).toBeTruthy()

  option!.click()
  await flushPromises()
  await nextTick()
}
