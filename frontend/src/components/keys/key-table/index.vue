<script setup lang="ts">
import type { KeyRecord } from '@/features/keys/types'
import { Copy, Pencil, Power, Trash2 } from 'lucide-vue-next'
import DataTable from '@/components/common/data-table/index.vue'
import { REALM_OPTIONS } from '@/features/keys/schema'

withDefaults(defineProps<{
  rows: KeyRecord[]
  /** 行级动作锁：`toggle:${id}` / `remove:${id}` */
  isLocked?: (key: string) => boolean
}>(), {
  isLocked: () => false,
})

const emit = defineEmits<{
  edit: [record: KeyRecord]
  toggle: [record: KeyRecord]
  remove: [record: KeyRecord]
  /** 复制明文：由父级读取 revealKey 后写入剪贴板，列表本身不碰明文接口 */
  copyPlain: [record: KeyRecord]
  create: []
}>()

const REALM_COLOR: Record<string, string> = {
  auto: 'var(--amber)',
  cn: 'var(--emerald)',
  intl: 'var(--text-secondary)',
  codearts: 'var(--text-secondary)',
  quwork: 'var(--amber)',
  doubaowork: 'var(--amber)',
  trae: 'var(--text-secondary)',
}

function realmLabel(value: string): string {
  return REALM_OPTIONS.find(option => option.value === value)?.label ?? '全部渠道（跟随面板）'
}

function realmColor(value: string): string {
  return REALM_COLOR[value] ?? 'var(--text-faint)'
}

function hasConstraint(record: KeyRecord): boolean {
  return record.models.length > 0 || record.accounts.length > 0 || record.concurrencyLimit !== null
}
</script>

<template>
  <DataTable
    :empty="rows.length === 0"
    aria-label="API Key 列表"
  >
    <template #empty>
      <div class="mp-empty">
        <div class="mp-empty-title">
          没有匹配的 API Key
        </div>
        <div class="mp-empty-desc">
          尝试调整搜索关键词或筛选条件，或直接新建一个密钥。
        </div>
        <button type="button" class="mp-btn is-compact is-primary" @click="emit('create')">
          + 新建密钥
        </button>
      </div>
    </template>
    <template #colgroup>
      <col style="width: 20%">
      <col style="width: 18%">
      <col style="width: 15%">
      <col style="width: 15%">
      <col style="width: 9%">
      <col style="width: 13%">
      <col style="width: 10%">
    </template>
    <template #head>
      <th scope="col">
        名称
      </th>
      <th scope="col">
        密钥掩码
      </th>
      <th scope="col">
        作用出口
      </th>
      <th scope="col">
        访问约束
      </th>
      <th scope="col">
        状态
      </th>
      <th scope="col" class="mp-num">
        创建时间
      </th>
      <th scope="col" />
    </template>
    <tr v-for="record in rows" :key="record.id" :class="{ 'is-muted': !record.enabled }">
      <td>
        <div class="kx-name">
          {{ record.name }}
        </div>
      </td>
      <td>
        <div class="kx-mask-cell">
          <span class="kx-mask">{{ record.masked }}</span>
          <button
            type="button"
            class="mp-icon-btn"
            title="复制明文"
            aria-label="复制明文"
            :disabled="isLocked(`copy:${record.id}`)"
            @click="emit('copyPlain', record)"
          >
            <Copy :size="13" />
          </button>
        </div>
      </td>
      <td>
        <span v-if="record.realm === ''" class="kx-realm is-follow">{{ realmLabel('') }}</span>
        <span v-else class="kx-realm">
          <span class="kx-realm-dot" :style="{ background: realmColor(record.realm) }" />
          {{ realmLabel(record.realm) }}
        </span>
      </td>
      <td>
        <div v-if="hasConstraint(record)" class="kx-constraints">
          <span v-if="record.models.length" class="mp-badge is-outline">模型 {{ record.models.length }}</span>
          <span v-if="record.accounts.length" class="mp-badge is-outline">账号 {{ record.accounts.length }}</span>
          <span v-if="record.concurrencyLimit !== null" class="mp-badge is-outline">并发 {{ record.concurrencyLimit }}</span>
        </div>
        <span v-else class="mp-badge is-outline is-muted">不限</span>
      </td>
      <td>
        <span class="kx-state" :class="record.enabled ? 'is-on' : 'is-off'">
          <span class="kx-state-dot" />{{ record.enabled ? '启用' : '停用' }}
        </span>
      </td>
      <td class="kx-date">
        {{ record.createdAt || '—' }}
      </td>
      <td class="is-ops">
        <div class="kx-ops">
          <button type="button" class="mp-icon-btn" title="编辑" @click="emit('edit', record)">
            <Pencil :size="13" />
          </button>
          <button
            type="button"
            class="mp-icon-btn"
            :title="record.enabled ? '停用' : '启用'"
            :disabled="isLocked(`toggle:${record.id}`)"
            @click="emit('toggle', record)"
          >
            <Power :size="13" />
          </button>
          <button
            type="button"
            class="mp-icon-btn is-danger"
            title="删除"
            :disabled="isLocked(`remove:${record.id}`)"
            @click="emit('remove', record)"
          >
            <Trash2 :size="13" />
          </button>
        </div>
      </td>
    </tr>
  </DataTable>
</template>

<style scoped>
/* 密钥表格 */
.kx-name {
  font-weight: 600;
  color: var(--text-strong);
}

.kx-mask-cell {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.kx-mask {
  padding: 2px 7px;
  border: 1px solid var(--border-default);
  border-radius: 4px;
  background: var(--bg-subtle);
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-secondary);
  white-space: nowrap;
}

.kx-realm {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 8px;
  border: 1px solid var(--border-default);
  border-radius: 999px;
  background: var(--bg-surface);
  font-size: 11px;
  font-weight: 500;
  color: var(--text-secondary);
  white-space: nowrap;
}

.kx-realm.is-follow {
  border-style: dashed;
  background: var(--bg-subtle);
  color: var(--text-muted);
}

.kx-realm-dot {
  width: 6px;
  height: 6px;
  flex-shrink: 0;
  border-radius: 999px;
}

.kx-constraints {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 4px;
}

.kx-state {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11px;
  font-weight: 500;
  white-space: nowrap;
}

.kx-state-dot {
  width: 5px;
  height: 5px;
  border-radius: 999px;
  background: currentcolor;
}

.kx-state.is-on {
  background: color-mix(in srgb, var(--emerald) 10%, transparent);
  color: var(--emerald);
}

.kx-state.is-off {
  background: var(--bg-sunken);
  color: var(--text-muted);
}

.kx-date {
  font-family: var(--font-mono);
  font-size: 12px;
  color: var(--text-faint);
  text-align: right;
  white-space: nowrap;
}

.kx-ops {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 2px;
}
</style>
