<script setup lang="ts">
import { useQuery } from '@tanstack/vue-query'
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { fetchSettingsOverview } from '@/api/modules/settings'
import { queryKeys } from '@/api/queryKeys'
import { useHealthMonitor } from '@/composables/useHealthMonitor'
import { NAV_ENTRIES } from '@/lib/navigation'

const route = useRoute()
const { health } = useHealthMonitor()

const settingsQuery = useQuery({
  queryKey: queryKeys.settings.overview,
  queryFn: fetchSettingsOverview,
  staleTime: 60_000,
})

const counts = computed<Partial<Record<'accounts' | 'keys', number>>>(() => ({
  accounts: health.value?.accounts,
  keys: settingsQuery.data.value?.keyCount,
}))

const currentPath = computed(() => route.path)
</script>

<template>
  <aside
    class="flex h-full w-[220px] shrink-0 select-none flex-col border-r border-[var(--border-default)] bg-[var(--bg-sidebar)] max-[860px]:w-[192px]"
    aria-label="主导航"
  >
    <div class="flex h-[52px] shrink-0 items-center gap-2.5 border-b border-[var(--border-default)] px-4">
      <div
        class="grid h-[24px] w-[24px] place-items-center rounded-[4px] bg-[var(--accent-ink)] text-[12px] font-semibold text-[var(--accent-ink-fg)]"
        aria-hidden="true"
      >
        m
      </div>
      <span class="text-[15px] font-semibold tracking-[-0.02em] text-[var(--text-strong)]">muxpool2api</span>
    </div>

    <nav class="mp-scroll flex min-h-0 flex-1 flex-col gap-[2px] overflow-y-auto px-2.5 py-3">
      <RouterLink
        v-for="entry in NAV_ENTRIES"
        :key="entry.to"
        :to="entry.to"
        class="flex h-[32px] items-center gap-2.5 rounded-md px-2.5 text-[13px] font-normal text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] max-[860px]:gap-2 max-[860px]:px-2"
        :class="currentPath === entry.to
          ? 'bg-[var(--bg-active-nav)] font-medium text-[var(--text-primary)]'
          : ''"
      >
        <component :is="entry.icon" :size="15" :stroke-width="1.75" class="shrink-0 opacity-75" :class="currentPath === entry.to ? 'opacity-95' : ''" />
        <span class="truncate">{{ entry.label }}</span>
        <span v-if="entry.count" class="mp-mono ml-auto text-[11px] text-[var(--text-faint)]">{{ counts[entry.count] ?? '' }}</span>
      </RouterLink>
    </nav>
  </aside>
</template>
