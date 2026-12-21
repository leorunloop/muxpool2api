<script setup lang="ts">
import type { ProxySlot } from '@/features/tasks/types'
import { Pencil, Plus, Trash2 } from 'lucide-vue-next'
import DataTable from '@/components/common/data-table/index.vue'
import EmptyState from '@/components/common/empty-state/index.vue'

const props = defineProps<{
  rows: ProxySlot[]
  loading: boolean
  error: string | null
  isLocked: (key: string) => boolean
}>()

const emit = defineEmits<{
  test: [slot: ProxySlot]
  edit: [slot: ProxySlot]
  remove: [slot: ProxySlot]
  create: []
  retry: []
}>()

function connectivity(slot: ProxySlot): { label: string, tone: string } {
  if (slot.connected === true)
    return { label: '可连通', tone: 'is-ok' }
  if (slot.connected === false)
    return { label: '不可达', tone: 'is-error' }
  return { label: '未检测', tone: 'is-unknown' }
}
</script>

<template>
  <DataTable
    :loading="loading && rows.length === 0"
    :error="error && rows.length === 0 ? error : null"
    :empty="rows.length === 0"
    aria-label="代理槽位列表"
  >
    <template #loading>
      <div class="mp-skeleton" aria-hidden="true">
        <div v-for="index in 4" :key="index" class="mp-skeleton-row" />
      </div>
    </template>
    <template #error="{ message }">
      <span>{{ message }}</span>
      <button type="button" class="mp-btn is-compact" @click="emit('retry')">
        重试
      </button>
    </template>
    <template #empty>
      <EmptyState title="还没有代理槽位" description="槽位留空表示直连；新增后可在账号池绑定。">
        <template #action>
          <button type="button" class="mp-btn is-compact is-primary" @click="emit('create')">
            <Plus class="size-3.5" aria-hidden="true" />
            新增槽位
          </button>
        </template>
      </EmptyState>
    </template>
    <template #colgroup>
      <col style="width: 22%">
      <col style="width: 30%">
      <col style="width: 12%">
      <col style="width: 13%">
      <col style="width: 11%">
      <col style="width: 12%">
    </template>
    <template #head>
      <th scope="col">
        名称
      </th>
      <th scope="col">
        代理地址
      </th>
      <th scope="col" class="mp-num">
        绑定账号
      </th>
      <th scope="col">
        连通性
      </th>
      <th scope="col">
        状态
      </th>
      <th scope="col" class="mp-num" aria-label="操作" />
    </template>
    <tr v-for="slot in rows" :key="slot.id" :class="{ 'is-muted': !slot.enabled }">
      <td>
        <span class="mp-cell-task-name" :title="slot.name">{{ slot.name }}</span>
      </td>
      <td>
        <span class="mp-cell-ellipsis">
          <span v-if="slot.url" :title="slot.url">{{ slot.url }}</span>
          <span v-else class="is-empty">直连</span>
        </span>
      </td>
      <td class="mp-num mp-time">
        {{ slot.bound }} 个
      </td>
      <td>
        <span class="mp-status" :class="connectivity(slot).tone">
          <span class="mp-status-dot" aria-hidden="true" />
          {{ connectivity(slot).label }}
        </span>
      </td>
      <td>
        <span class="mp-status" :class="slot.enabled ? 'is-on' : 'is-off'">
          <span class="mp-status-dot" aria-hidden="true" />
          {{ slot.enabled ? '启用' : '停用' }}
        </span>
      </td>
      <td class="is-ops">
        <span class="mp-actions">
          <button
            type="button"
            class="mp-action"
            :disabled="props.isLocked(`test:${slot.id}`)"
            :aria-label="`测试 ${slot.name}`"
            @click="emit('test', slot)"
          >
            测试
          </button>
          <button
            type="button"
            class="mp-icon-btn"
            :aria-label="`编辑 ${slot.name}`"
            @click="emit('edit', slot)"
          >
            <Pencil class="size-3.5" aria-hidden="true" />
          </button>
          <button
            type="button"
            class="mp-icon-btn is-danger"
            :disabled="props.isLocked(`slot:${slot.id}`)"
            :aria-label="`删除 ${slot.name}`"
            @click="emit('remove', slot)"
          >
            <Trash2 class="size-3.5" aria-hidden="true" />
          </button>
        </span>
      </td>
    </tr>
  </DataTable>
</template>
