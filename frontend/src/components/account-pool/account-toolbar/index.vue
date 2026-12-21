<script setup lang="ts">
import type { Component } from 'vue'
import type { ActionSpec, ToolbarSpec } from '@/features/accounts/actions'
import { Boxes, CheckCircle2, ChevronDown, KeyRound, Power, PowerOff, RefreshCw, Search, Square, X, Zap } from 'lucide-vue-next'
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import Select from '@/components/ui/select/index.vue'
import { EXPIRY_FILTER_OPTIONS } from '@/features/accounts/shared/expiry'

const props = defineProps<{
  mode: 'list' | 'disabled' | 'logs'
  counts: { list: number, disabled: number, logs: number }
  selectedCount: number
  search: string
  status: string
  expiry: string
  toolbar: ToolbarSpec[]
  batchActions: ActionSpec[]
  busyBatch: string | null
  disabledReason: string | null
  testRunning?: boolean
  testOtherRunning?: boolean
  testCancelling?: boolean
  testProgress?: { completed: number, total: number } | null
}>()

const emit = defineEmits<{
  'update:mode': [value: 'list' | 'disabled' | 'logs']
  'update:search': [value: string]
  'update:status': [value: string]
  'update:expiry': [value: string]
  'runToolbar': [spec: ToolbarSpec]
  'runBatch': [spec: ActionSpec]
  'stopTest': []
  'openImport': []
  'clearSelection': []
}>()

const menuOpen = ref(false)
const menuRef = ref<HTMLElement | null>(null)

const STATUS_FILTER_OPTIONS = [
  { value: 'all', label: '全部状态' },
  { value: 'enabled', label: '已启用' },
  { value: 'disabled', label: '已停用' },
] as const

const primaryActions = computed<ToolbarSpec[]>(() => {
  const list: ToolbarSpec[] = []
  const testAll = props.toolbar.find(spec => spec.id === 'test-all')
  const credits = props.toolbar.find(spec => spec.id.startsWith('credits'))
  const checkin = props.toolbar.find(spec => spec.id.includes('checkin'))
  if (testAll)
    list.push(testAll)
  if (credits)
    list.push(credits)
  if (checkin)
    list.push(checkin)
  return list
})

const isBusy = computed(() => props.busyBatch !== null || props.testRunning === true || props.testOtherRunning === true)

const poolActions = computed(() => {
  const primaryIds = new Set(primaryActions.value.map(spec => spec.id))
  return props.toolbar.filter(spec =>
    spec.id !== 'enable-all'
    && spec.id !== 'disable-all'
    && !primaryIds.has(spec.id),
  )
})
const allActions = computed(() => props.toolbar.filter(spec => spec.id === 'enable-all' || spec.id === 'disable-all'))
const hasBatchMenu = computed(() => poolActions.value.length > 0 || allActions.value.length > 0)
const batchEnabled = computed(() => props.batchActions.filter(spec => spec.id !== 'delete'))
const batchDanger = computed(() => props.batchActions.find(spec => spec.id === 'delete'))

const modes = computed(() => [
  {
    value: 'list' as const,
    label: '账号列表',
    count: props.counts.list,
    warn: false,
  },
  {
    value: 'disabled' as const,
    label: '禁用与限流',
    count: props.counts.disabled,
    warn: props.counts.disabled > 0,
  },
  {
    value: 'logs' as const,
    label: '签到与活跃',
    count: props.counts.logs,
    warn: false,
  },
])

function toolbarIcon(spec: ToolbarSpec): Component {
  if (spec.id === 'test-all')
    return props.testRunning ? Square : Zap
  if (spec.id === 'enable-all')
    return Power
  if (spec.id === 'disable-all')
    return PowerOff
  if (spec.id.includes('checkin'))
    return CheckCircle2
  if (spec.id === 'refresh-all' || spec.id === 'keepalive')
    return KeyRound
  if (spec.id.includes('models'))
    return Boxes
  return RefreshCw
}

function primaryLabel(spec: ToolbarSpec): string {
  if (spec.id === 'test-all') {
    if (props.testRunning) {
      if (props.testCancelling)
        return '停止中…'
      return props.testProgress
        ? `停止 ${props.testProgress.completed}/${props.testProgress.total}`
        : '停止测试'
    }
    if (props.testOtherRunning)
      return '其他渠道测试中'
  }
  return spec.label
}

function onPrimaryClick(spec: ToolbarSpec): void {
  if (spec.id === 'test-all' && props.testRunning) {
    emit('stopTest')
    return
  }
  runToolbar(spec)
}

function runToolbar(spec: ToolbarSpec): void {
  menuOpen.value = false
  emit('runToolbar', spec)
}

function runBatch(spec: ActionSpec): void {
  emit('runBatch', spec)
}

function onDocClick(event: MouseEvent): void {
  if (!menuOpen.value)
    return
  if (menuRef.value && !menuRef.value.contains(event.target as Node))
    menuOpen.value = false
}

function onKeydown(event: KeyboardEvent): void {
  if (event.key === 'Escape' && menuOpen.value)
    menuOpen.value = false
}

onMounted(() => {
  document.addEventListener('click', onDocClick)
  document.addEventListener('keydown', onKeydown)
})
onBeforeUnmount(() => {
  document.removeEventListener('click', onDocClick)
  document.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <div class="ap-headbar">
    <div class="ap-head-left">
      <template v-if="selectedCount === 0">
        <div class="mp-tabs" role="tablist" aria-label="账号子视图">
          <button
            v-for="item in modes"
            :key="item.value"
            type="button"
            role="tab"
            class="mp-tab"
            :class="{ 'is-active': mode === item.value }"
            :aria-selected="mode === item.value"
            :title="`${item.label}（${item.count}）`"
            @click="emit('update:mode', item.value)"
          >
            {{ item.label }}
          </button>
        </div>
      </template>
      <div v-else class="ap-batchbar" role="toolbar" aria-label="批量操作">
        <span class="ap-batch-count">已选 {{ selectedCount }} 项</span>
        <button
          v-for="spec in batchEnabled"
          :key="spec.id"
          type="button"
          class="ap-batch-btn"
          :disabled="isBusy"
          @click="runBatch(spec)"
        >
          {{ spec.label }}
        </button>
        <button
          v-if="batchDanger"
          type="button"
          class="ap-batch-btn is-danger"
          :disabled="isBusy"
          @click="runBatch(batchDanger)"
        >
          {{ batchDanger.label }}
        </button>
        <button type="button" class="ap-batch-cancel" aria-label="取消选择" @click="emit('clearSelection')">
          <X :size="12" />
          取消
        </button>
      </div>
    </div>

    <div v-if="mode === 'list'" class="ap-head-right">
      <template v-if="disabledReason === null">
        <div class="ap-search-wrap">
          <Search :size="12" class="ap-search-icon" />
          <input
            class="ap-search"
            type="search"
            :value="search"
            placeholder="搜索昵称、备注或 UID..."
            @input="emit('update:search', ($event.target as HTMLInputElement).value)"
          >
        </div>
        <Select
          :model-value="status"
          :options="STATUS_FILTER_OPTIONS"
          aria-label="状态筛选"
          trigger-class="min-w-[88px]"
          @update:model-value="emit('update:status', String($event))"
        />
        <Select
          :model-value="expiry"
          :options="EXPIRY_FILTER_OPTIONS"
          aria-label="临期分组"
          trigger-class="min-w-[96px]"
          @update:model-value="emit('update:expiry', String($event))"
        />
        <div v-if="primaryActions.length || hasBatchMenu" class="ap-divider" />
        <div v-if="primaryActions.length || hasBatchMenu" ref="menuRef" class="ap-menu-wrap">
          <div class="ap-split-group">
            <button
              v-for="spec in primaryActions"
              :key="spec.id"
              type="button"
              class="ap-split-btn"
              :class="{ 'is-stopping': spec.id === 'test-all' && testRunning }"
              :title="spec.id === 'test-all' && testRunning ? '点击停止当前批量测试' : undefined"
              :disabled="spec.id === 'test-all' && testRunning ? Boolean(testCancelling) : isBusy"
              @click="onPrimaryClick(spec)"
            >
              <component
                :is="toolbarIcon(spec)"
                :size="spec.id === 'test-all' && testRunning ? 11 : 13"
                :stroke-width="1.8"
                class="ap-split-ic"
                :class="{ 'animate-spin': busyBatch === spec.id && spec.id.startsWith('credits') }"
              />
              <span>{{ primaryLabel(spec) }}</span>
            </button>
            <button
              v-if="hasBatchMenu"
              type="button"
              class="ap-split-btn ap-split-more"
              :class="{ 'is-open': menuOpen }"
              aria-haspopup="menu"
              :aria-expanded="menuOpen"
              :disabled="isBusy"
              @click.stop="menuOpen = !menuOpen"
            >
              <span>更多操作</span>
              <ChevronDown :size="12" :stroke-width="1.9" class="ap-chevron" :class="{ 'is-open': menuOpen }" />
            </button>
          </div>
          <Transition name="ap-pop">
            <div v-if="menuOpen" class="ap-popover" role="menu" aria-label="渠道批量维护" @click.stop>
              <template v-if="poolActions.length">
                <span class="ap-popover-title">渠道维护</span>
                <button
                  v-for="spec in poolActions"
                  :key="spec.id"
                  type="button"
                  role="menuitem"
                  class="ap-popover-item"
                  :class="{ 'is-danger': spec.danger }"
                  :disabled="isBusy"
                  @click="runToolbar(spec)"
                >
                  <component :is="toolbarIcon(spec)" :size="13" :stroke-width="1.8" class="ap-popover-ic" />
                  <span>{{ spec.label }}</span>
                </button>
              </template>
              <template v-if="allActions.length">
                <div v-if="poolActions.length" class="ap-popover-sep" />
                <span class="ap-popover-title">启停控制</span>
                <button
                  v-for="spec in allActions"
                  :key="spec.id"
                  type="button"
                  role="menuitem"
                  class="ap-popover-item"
                  :class="{ 'is-ok': spec.id === 'enable-all', 'is-danger': spec.danger || spec.id === 'disable-all' }"
                  :disabled="isBusy"
                  @click="runToolbar(spec)"
                >
                  <component :is="toolbarIcon(spec)" :size="13" :stroke-width="1.8" class="ap-popover-ic" />
                  <span>{{ spec.label }}</span>
                </button>
              </template>
            </div>
          </Transition>
        </div>
      </template>
      <span v-else class="ap-unavailable">{{ disabledReason }}</span>
    </div>
  </div>
</template>

<style scoped>
.ap-headbar {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  padding: 9px 16px;
  border-bottom: 1px solid var(--border-subtle);
  flex-wrap: wrap;
}

.ap-head-left {
  display: flex;
  align-items: center;
  min-width: 0;
  flex: 1;
}

.ap-batchbar {
  display: flex;
  align-items: center;
  gap: 6px;
}

.ap-batch-count {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-strong);
  margin-right: 4px;
  white-space: nowrap;
}

.ap-batch-btn {
  height: 24px;
  padding: 0 9px;
  border-radius: 6px;
  font-size: 12px;
  font-weight: 500;
  border: 1px solid var(--border-default);
  background: var(--bg-surface);
  color: var(--text-primary);
  cursor: pointer;
}

.ap-batch-btn:hover:not(:disabled) {
  background: var(--bg-hover);
  border-color: var(--border-strong);
}

.ap-batch-btn.is-danger {
  color: var(--red);
}

.ap-batch-btn.is-danger:hover:not(:disabled) {
  background: var(--red-row);
  border-color: color-mix(in srgb, var(--red) 30%, var(--border-default));
}

.ap-batch-btn:disabled {
  opacity: 0.5;
}

.ap-batch-cancel {
  display: inline-flex;
  align-items: center;
  gap: 3px;
  font-size: 12px;
  color: var(--text-secondary);
  padding: 0 6px;
  height: 24px;
  border-radius: 6px;
  cursor: pointer;
}

.ap-batch-cancel:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
}

.ap-head-right {
  display: flex;
  align-items: center;
  gap: 7px;
  flex-wrap: wrap;
}

.ap-search-wrap {
  position: relative;
}

.ap-search-icon {
  position: absolute;
  left: 8px;
  top: 50%;
  transform: translateY(-50%);
  color: var(--text-faint);
  pointer-events: none;
}

.ap-search {
  width: 204px;
  height: 28px;
  padding: 0 8px 0 26px;
  border-radius: 6px;
  border: 1px solid var(--border-default);
  background: var(--bg-surface);
  font-size: 12px;
  color: var(--text-primary);
  outline: none;
  transition: width 0.15s ease, border-color 0.12s ease;
}

.ap-search::placeholder {
  color: var(--text-faint);
}

.ap-search:focus {
  width: 232px;
  border-color: var(--border-strong);
}

.ap-divider {
  width: 1px;
  height: 16px;
  background: var(--border-default);
  margin: 0 2px;
}

.ap-menu-wrap {
  position: relative;
}

.ap-split-group {
  display: inline-flex;
  align-items: stretch;
  height: 28px;
  border-radius: 6px;
  overflow: hidden;
  border: 1px solid var(--border-default);
  background: var(--bg-surface);
  box-shadow: var(--shadow-xs);
  transition: border-color 0.12s ease, box-shadow 0.12s ease;
}

.ap-split-group:hover {
  border-color: var(--border-strong);
}

.ap-split-btn {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  height: 100%;
  padding: 0 10px;
  border-right: 1px solid var(--border-subtle);
  background: transparent;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-primary);
  white-space: nowrap;
  cursor: pointer;
  transition: background 0.12s ease, color 0.12s ease;
}

.ap-split-btn:last-child {
  border-right: 0;
}

.ap-split-btn:hover:not(:disabled) {
  background: var(--bg-hover);
  color: var(--text-strong);
}

.ap-split-btn:disabled {
  opacity: 0.5;
  cursor: default;
}

.ap-split-ic {
  color: var(--text-muted);
  flex-shrink: 0;
  transition: color 0.12s ease;
}

.ap-split-btn:hover:not(:disabled) .ap-split-ic {
  color: var(--text-primary);
}

.ap-split-btn.is-stopping {
  color: var(--red);
  background: color-mix(in srgb, var(--red) 7%, var(--bg-surface));
}

.ap-split-btn.is-stopping .ap-split-ic {
  color: var(--red);
}

.ap-split-btn.is-stopping:hover:not(:disabled) {
  background: var(--red-row);
  color: var(--red);
}

.ap-split-more {
  padding: 0 9px;
  color: var(--text-secondary);
}

.ap-split-more.is-open {
  background: var(--bg-active-pill);
  color: var(--text-strong);
}

.ap-chevron {
  color: var(--text-faint);
  transition: transform 0.14s ease, color 0.12s ease;
}

.ap-chevron.is-open {
  transform: rotate(180deg);
  color: var(--text-primary);
}

.ap-popover {
  position: absolute;
  top: calc(100% + 6px);
  right: 0;
  z-index: var(--z-dropdown);
  min-width: 184px;
  padding: 5px;
  border-radius: 9px;
  border: 1px solid var(--border-default);
  background: var(--bg-surface);
  box-shadow: var(--shadow-popover);
}

.ap-popover-title {
  display: block;
  padding: 4px 8px 3px;
  font-size: 10px;
  font-weight: 600;
  color: var(--text-faint);
  letter-spacing: 0.04em;
}

.ap-popover-sep {
  height: 1px;
  background: var(--border-subtle);
  margin: 4px 4px;
}

.ap-popover-item {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
  height: 30px;
  padding: 0 8px;
  border-radius: 6px;
  text-align: left;
  font-size: 12px;
  font-weight: 500;
  color: var(--text-primary);
  cursor: pointer;
  transition: background 0.1s ease, color 0.1s ease;
}

.ap-popover-ic {
  color: var(--text-muted);
  flex-shrink: 0;
  transition: color 0.1s ease;
}

.ap-popover-item:hover:not(:disabled) {
  background: var(--bg-hover);
  color: var(--text-strong);
}

.ap-popover-item:hover:not(:disabled) .ap-popover-ic {
  color: var(--text-primary);
}

.ap-popover-item.is-ok .ap-popover-ic {
  color: var(--emerald);
}

.ap-popover-item.is-ok:hover:not(:disabled) {
  background: color-mix(in srgb, var(--emerald) 10%, var(--bg-surface));
  color: var(--emerald);
}

.ap-popover-item.is-danger {
  color: var(--red);
}

.ap-popover-item.is-danger .ap-popover-ic {
  color: var(--red);
}

.ap-popover-item.is-danger:hover:not(:disabled) {
  background: var(--red-row);
  color: var(--red);
}

.ap-popover-item:disabled {
  opacity: 0.45;
  cursor: default;
}

.ap-pop-enter-active,
.ap-pop-leave-active {
  transition: opacity 0.12s ease, transform 0.12s ease;
}

.ap-pop-enter-from,
.ap-pop-leave-to {
  opacity: 0;
  transform: translateY(-3px);
}

.ap-unavailable {
  font-size: 12px;
  color: var(--amber);
}
</style>
