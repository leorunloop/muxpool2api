<script setup lang="ts">
import DataTableSortTh from '@/components/common/data-table/sort-th.vue'

/** 账号池表头：三种视图共用；排序列统一走 DataTableSortTh（aria-sort 与图标由组件维护）。 */
type SortKey = 'account' | 'status' | 'quota' | 'usage' | 'expiry'

const props = defineProps<{
  mode: 'list' | 'disabled' | 'trash' | 'logs'
  sortKey: SortKey
  sortAsc: boolean
  allChecked: boolean
  someChecked: boolean
}>()

const emit = defineEmits<{
  (event: 'toggleSort', key: SortKey): void
  (event: 'toggleAll'): void
}>()

function sortProps(key: SortKey) {
  return {
    active: props.sortKey === key,
    direction: props.sortKey === key
      ? (props.sortAsc ? 'asc' as const : 'desc' as const)
      : null,
  }
}

function onSort(key: SortKey): void {
  emit('toggleSort', key)
}

function toggleAll(): void {
  emit('toggleAll')
}
</script>

<template>
  <th class="ap-chk">
    <input
      type="checkbox"
      class="ap-check"
      :checked="allChecked"
      :indeterminate.prop="someChecked"
      aria-label="全选"
      @change="toggleAll"
    >
  </th>
  <th class="ap-account" scope="col">
    账号
  </th>

  <template v-if="mode === 'list'">
    <DataTableSortTh class="ap-status" v-bind="sortProps('status')" @sort="onSort('status')">
      状态
    </DataTableSortTh>
    <DataTableSortTh class="ap-quota" v-bind="sortProps('quota')" @sort="onSort('quota')">
      积分
    </DataTableSortTh>
    <DataTableSortTh class="ap-expiry" v-bind="sortProps('expiry')" @sort="onSort('expiry')">
      临期 / 凭证
    </DataTableSortTh>
    <th class="ap-checkin" scope="col">
      签到
    </th>
    <DataTableSortTh class="ap-usage" v-bind="sortProps('usage')" @sort="onSort('usage')">
      今日用量
    </DataTableSortTh>
    <th class="ap-sched" scope="col">
      调度
    </th>
  </template>

  <template v-else-if="mode === 'disabled'">
    <th class="ap-status" scope="col">
      状态
    </th>
    <th class="ap-quota" scope="col">
      积分
    </th>
    <th class="ap-expiry" scope="col">
      临期 / 凭证
    </th>
    <th class="ap-sched" scope="col">
      调度
    </th>
    <th class="ap-updated" scope="col">
      更新时间
    </th>
  </template>

  <template v-else>
    <th class="ap-checkin" scope="col">
      签到状态
    </th>
    <th class="ap-quota" scope="col">
      积分
    </th>
    <th class="ap-updated" scope="col">
      上次签到
    </th>
    <th class="ap-sched" scope="col">
      连续
    </th>
    <th class="ap-status" scope="col">
      渠道
    </th>
  </template>

  <th class="ap-ops-head" scope="col" aria-label="操作" />
</template>

<style scoped>
/* 表头私有样式：粘性复选框列、粘性操作列、列宽。父组件的 scoped 选择器不再穿透到这里。 */
.ap-chk {
  position: sticky;
  left: 0;
  width: 40px;
  min-width: 40px;
  padding-left: 0;
  padding-right: 0;
  text-align: center;
  z-index: 8;
  background: var(--bg-subtle);
  box-shadow: var(--shadow-sticky-left);
}

.ap-ops-head {
  position: sticky;
  right: 0;
  width: 274px;
  min-width: 274px;
  padding-left: 10px;
  padding-right: 14px;
  z-index: 8;
  background: var(--bg-subtle);
  box-shadow: var(--shadow-sticky-right);
}

.ap-account {
  min-width: 210px;
}

.ap-status {
  width: 116px;
}

.ap-quota {
  width: 176px;
}

.ap-expiry {
  width: 112px;
}

.ap-checkin {
  width: 106px;
}

.ap-usage {
  width: 152px;
}

.ap-sched {
  min-width: 118px;
}

.ap-updated {
  width: 96px;
}

.ap-check {
  width: 13.5px;
  height: 13.5px;
  accent-color: var(--accent-ink);
  cursor: pointer;
  vertical-align: middle;
}
</style>
