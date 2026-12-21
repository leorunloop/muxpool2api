<script setup lang="ts">
import type { RealmView } from '@/features/overview/model'
import { nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'

const props = defineProps<{
  views: RealmView[]
  active: string
}>()

const emit = defineEmits<{
  select: [id: string]
}>()

const scroller = ref<HTMLElement | null>(null)
const fadeLeft = ref(false)
const fadeRight = ref(false)

function measure(): void {
  const el = scroller.value
  if (!el) {
    return
  }
  fadeLeft.value = el.scrollLeft > 1
  fadeRight.value = el.scrollLeft + el.clientWidth < el.scrollWidth - 1
}

function onWheel(event: WheelEvent): void {
  const el = scroller.value
  if (!el || el.scrollWidth <= el.clientWidth || event.deltaY === 0) {
    return
  }
  event.preventDefault()
  el.scrollLeft += event.deltaY
  measure()
}

let observer: ResizeObserver | null = null

onMounted(async () => {
  await nextTick()
  measure()
  const el = scroller.value
  if (!el || typeof ResizeObserver === 'undefined') {
    return
  }
  observer = new ResizeObserver(measure)
  observer.observe(el)
})

watch(() => [props.views.length, props.active], () => nextTick().then(measure))

onBeforeUnmount(() => {
  observer?.disconnect()
})
</script>

<template>
  <div class="relative min-w-0 flex-1">
    <div
      v-show="fadeLeft"
      class="pointer-events-none absolute inset-y-0 left-0 z-10 w-6 bg-gradient-to-r from-[var(--bg-surface)] to-transparent"
    />
    <div
      v-show="fadeRight"
      class="pointer-events-none absolute inset-y-0 right-0 z-10 w-6 bg-gradient-to-l from-[var(--bg-surface)] to-transparent"
    />
    <div
      ref="scroller"
      class="mp-tabs mp-scroll overscroll-x-contain"
      role="tablist"
      @scroll="measure"
      @wheel="onWheel"
    >
      <button
        v-for="view in views"
        :key="view.id"
        type="button"
        role="tab"
        :aria-selected="view.id === active"
        class="mp-tab"
        :class="{
          'is-active': view.id === active,
          'is-muted': !view.configured && view.id !== active,
        }"
        :title="view.kind === 'auto' ? '虚拟出口（自动调度）' : undefined"
        @click="emit('select', view.id)"
      >
        {{ view.kind === 'auto' ? view.short : view.label }}
      </button>
    </div>
  </div>
</template>
