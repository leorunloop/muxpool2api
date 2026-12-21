<script setup lang="ts">
import { Copy } from 'lucide-vue-next'
import Dialog from '@/components/ui/dialog/index.vue'
import { useCopyFeedback } from '@/composables/useCopyFeedback'

const props = withDefaults(defineProps<{
  open: boolean
  name?: string
  secret?: string | null
}>(), {
  name: '',
  secret: null,
})

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const { copy } = useCopyFeedback()

function copySecret(): void {
  if (props.secret !== null && props.secret !== '') {
    void copy(props.secret, '明文密钥')
  }
}
</script>

<template>
  <Dialog
    :open="open"
    :title="name ? `查看明文 — ${name}` : '查看明文密钥'"
    description="一次性展示，关闭后立即从页面与内存中清除"
    size="md"
    @update:open="emit('update:open', $event)"
  >
    <div class="kx-reveal-box" data-testid="key-reveal-value">
      <span>{{ secret ?? '' }}</span>
      <button type="button" class="mp-btn mp-btn-sm shrink-0" @click="copySecret">
        <Copy :size="12" />
        复制明文
      </button>
    </div>
    <p class="kx-warn">
      请勿在公开仓库或截图里暴露明文密钥。若怀疑泄露，请立即停用或删除该密钥并重新签发。
    </p>
    <div class="kx-form-actions">
      <button type="button" class="mp-btn is-compact is-primary" @click="emit('update:open', false)">
        我知道了
      </button>
    </div>
  </Dialog>
</template>

<style scoped>
/* 密钥回显弹窗 */
.kx-reveal-box {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  margin-top: 12px;
  padding: 10px 12px;
  border-radius: 8px;
  background: var(--accent-ink);
  font-family: var(--font-mono);
  font-size: 13px;
  color: var(--bg-surface);
  word-break: break-all;
}

.kx-reveal-box .mp-btn {
  border-color: color-mix(in srgb, var(--bg-surface) 30%, transparent);
  background: color-mix(in srgb, var(--bg-surface) 12%, transparent);
  color: var(--bg-surface);
}

.kx-warn {
  margin-top: 10px;
  padding: 8px 10px;
  border-radius: 6px;
  background: color-mix(in srgb, var(--amber) 10%, transparent);
  font-size: 12px;
  line-height: 1.6;
  color: var(--amber);
}

.kx-form-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  padding-top: 2px;
}
</style>
