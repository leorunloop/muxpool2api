<script setup lang="ts">
import type { ChannelTab } from '@/features/accounts/types'
import type { ChannelId } from '@/types/api'

defineProps<{
  tabs: ChannelTab[]
}>()

const model = defineModel<ChannelId>({ required: true })

function select(tab: ChannelTab): void {
  if (tab.id !== model.value)
    model.value = tab.id
}
</script>

<template>
  <div class="mp-tabs" role="tablist" aria-label="渠道切换">
    <button
      v-for="tab in tabs"
      :key="tab.id"
      type="button"
      role="tab"
      class="mp-tab"
      :class="{ 'is-active': tab.id === model, 'is-muted': Boolean(tab.disabledReason) }"
      :aria-selected="tab.id === model"
      :title="tab.disabledReason ?? `${tab.count} 个账号`"
      @click="select(tab)"
    >
      {{ tab.label }}
    </button>
  </div>
</template>
