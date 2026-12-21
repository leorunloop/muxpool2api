/**
 * 行级锁 key 的唯一拼装入/判定处。
 *
 * 历史 bug：动作写入 ``${channel}:${uid}:${actionId}``（3 段），
 * 表格与抽屉却用 ``pending.has(`${channel}:${uid}`)``（2 段）判定，
 * 结果行内忙碌态永远 false。全部调用方改为这里后不再各拼一套。
 */
export type ActionKey = `${string}:${string}:${string}`

export function actionKey(channel: string, uid: string, actionId: string): string {
  return `${channel}:${uid}:${actionId}`
}

/** 该账号是否有任意动作在途（按 ``channel:uid:`` 前缀判定，不依赖具体的 action 名） */
export function isAccountBusy(pending: ReadonlySet<string>, channel: string, uid: string): boolean {
  const prefix = `${channel}:${uid}:`
  for (const key of pending) {
    if (key.startsWith(prefix))
      return true
  }
  return false
}
