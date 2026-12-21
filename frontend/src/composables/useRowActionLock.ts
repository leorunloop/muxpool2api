import { ref } from 'vue'

/**
 * 行级动作锁：同一行（如同一账号 uid）同一时刻只允许一个在途操作，
 * 防止双击触发重复签到/刷新；key 一般用 uid 或 `${uid}:${action}`。
 */
export function useRowActionLock() {
  const pending = ref(new Set<string>())

  function isLocked(key: string): boolean {
    return pending.value.has(key)
  }

  async function run<T>(key: string, action: () => Promise<T>): Promise<T | undefined> {
    if (pending.value.has(key)) {
      return undefined
    }
    pending.value.add(key)
    try {
      return await action()
    }
    finally {
      pending.value.delete(key)
    }
  }

  return { pending, isLocked, run }
}
