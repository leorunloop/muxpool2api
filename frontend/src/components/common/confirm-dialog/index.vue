<script setup lang="ts">
import {
  DialogContent,
  DialogDescription,
  DialogOverlay,
  DialogPortal,
  DialogRoot,
  DialogTitle,
} from 'reka-ui'
import { confirmState, settleConfirm } from './useConfirm'

function onOpenChange(next: boolean): void {
  if (!next)
    settleConfirm(false)
}
</script>

<template>
  <DialogRoot :open="confirmState.open" @update:open="onOpenChange">
    <DialogPortal>
      <DialogOverlay class="fixed inset-0 z-50 bg-black/45 duration-150 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0" />
      <DialogContent
        class="confirm-card fixed left-1/2 top-[42%] z-50 w-[calc(100%-2rem)] max-w-[400px] -translate-x-1/2 -translate-y-1/2 overflow-hidden rounded-[8px] border border-[var(--border-default)] bg-[var(--bg-surface)] duration-150 data-[state=open]:animate-in data-[state=closed]:animate-out data-[state=closed]:fade-out-0 data-[state=open]:fade-in-0 data-[state=closed]:zoom-out-95 data-[state=open]:zoom-in-95 focus:outline-none"
      >
        <div class="px-6 pb-5 pt-6">
          <DialogTitle class="text-[15px] font-semibold leading-snug tracking-[-0.015em] text-[var(--text-strong)]">
            {{ confirmState.title }}
          </DialogTitle>
          <DialogDescription
            v-if="confirmState.description"
            class="mt-2 text-[13px] leading-[1.65] text-[var(--text-muted)]"
          >
            {{ confirmState.description }}
          </DialogDescription>
          <DialogDescription v-else class="sr-only">
            {{ confirmState.title }}
          </DialogDescription>
        </div>

        <div class="flex items-center justify-end gap-2 border-t border-[var(--border-subtle)] px-6 py-3">
          <button type="button" class="confirm-btn confirm-cancel-btn" @click="settleConfirm(false)">
            {{ confirmState.cancelText }}
          </button>
          <button
            type="button"
            class="confirm-btn"
            :class="confirmState.danger ? 'confirm-danger-btn' : 'confirm-primary-btn'"
            @click="settleConfirm(true)"
          >
            {{ confirmState.confirmText }}
          </button>
        </div>
      </DialogContent>
    </DialogPortal>
  </DialogRoot>
</template>

<style scoped>
.confirm-card {
  box-shadow: var(--shadow-dialog);
}

.confirm-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  height: 32px;
  padding: 0 12px;
  border-radius: 6px;
  font-family: inherit;
  font-size: 13px;
  font-weight: 500;
  white-space: nowrap;
  cursor: pointer;
  transition:
    background-color 0.12s ease,
    border-color 0.12s ease,
    color 0.12s ease,
    transform 0.08s ease;
}

.confirm-btn:active {
  transform: scale(0.98);
}

.confirm-btn:focus-visible {
  outline: 2px solid color-mix(in srgb, var(--accent-ink) 35%, transparent);
  outline-offset: 1px;
}

.confirm-cancel-btn {
  border: 1px solid transparent;
  background: var(--bg-hover);
  color: var(--text-primary);
}

.confirm-cancel-btn:hover {
  border-color: transparent;
  background: var(--bg-active-nav);
  color: var(--text-strong);
}

.confirm-primary-btn {
  border: 1px solid transparent;
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
}

.confirm-primary-btn:hover {
  background: color-mix(in srgb, var(--accent-ink) 88%, var(--bg-surface));
}

.confirm-danger-btn {
  border: 1px solid transparent;
  background: var(--red);
  color: #ffffff;
}

.confirm-danger-btn:hover {
  border-color: transparent;
  background: color-mix(in srgb, var(--red) 90%, black);
}
</style>
