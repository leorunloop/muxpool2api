<script setup lang="ts">
import type { ChatModel } from '@/features/models/types'
import { Check, Copy, MessageSquareText } from 'lucide-vue-next'
import {
  allHealthyAccountsDisabled,
  channelShortLabel,
  creditLabel,
  creditTone,
  formatTokenCount,
  vendorOf,
} from '@/features/models/display'

withDefaults(defineProps<{
  models: ChatModel[]
  copiedId?: string | null
  healthyAccounts?: number
  hasCredits?: boolean
  hasTemperature?: boolean
}>(), {
  copiedId: null,
  healthyAccounts: 0,
  hasCredits: true,
  hasTemperature: true,
})

const emit = defineEmits<{
  copy: [id: string]
  test: [model: ChatModel]
}>()
</script>

<template>
  <div class="mx-card-scroll mp-scroll">
    <div class="mx-cards">
      <article v-for="model in models" :key="model.id" class="mx-card">
        <div class="mx-card-head">
          <div class="min-w-0">
            <div class="mx-model-main">
              <span class="mx-model-id" role="button" tabindex="0" @click="emit('copy', model.id)" @keydown.enter.prevent="emit('copy', model.id)">{{ model.id }}</span>
              <button
                type="button"
                class="mx-copy"
                :class="{ 'is-copied': copiedId === model.id }"
                :title="copiedId === model.id ? '已复制' : '复制模型 ID'"
                :aria-label="copiedId === model.id ? '已复制模型 ID' : '复制模型 ID'"
                @click="emit('copy', model.id)"
              >
                <Check v-if="copiedId === model.id" :size="12" :stroke-width="2" aria-hidden="true" />
                <Copy v-else :size="12" :stroke-width="1.8" aria-hidden="true" />
              </button>
            </div>
            <div class="mx-model-sub">
              {{ model.name }}<span class="mx-sep">·</span>{{ vendorOf(model) }}
            </div>
            <div v-if="model.channels.length > 0 || model.disabledAccounts > 0" class="mx-model-badges">
              <span
                v-for="channel in model.channels"
                :key="channel"
                class="mx-channel-badge"
                :data-channel="channel"
              >
                {{ channelShortLabel(channel) }}
              </span>
              <span
                v-if="model.disabledAccounts > 0"
                class="mx-disabled-accounts"
                :class="{ 'is-warning': allHealthyAccountsDisabled(model, healthyAccounts) }"
              >
                已禁用 {{ model.disabledAccounts }} 账号
              </span>
            </div>
          </div>
          <span v-if="hasCredits" class="mx-credit" :class="`is-${creditTone(model.credits)}`">{{ creditLabel(model.credits) }}</span>
        </div>

        <p class="mx-card-desc">
          {{ model.description || '暂无模型描述' }}
        </p>

        <div class="mx-card-specs" :class="{ 'is-two-col': !hasTemperature }">
          <div>
            <div class="mx-card-spec-label">
              上下文
            </div>
            <div class="mx-card-spec-value">
              {{ formatTokenCount(model.contextLength) }}
            </div>
          </div>
          <div>
            <div class="mx-card-spec-label">
              最大输出
            </div>
            <div class="mx-card-spec-value">
              {{ formatTokenCount(model.maxOutputTokens) }}
            </div>
          </div>
          <div v-if="hasTemperature">
            <div class="mx-card-spec-label">
              默认采样
            </div>
            <div class="mx-card-spec-value">
              {{ model.temperature === null ? '—' : `T=${model.temperature.toFixed(1)}` }}
            </div>
          </div>
        </div>

        <div v-if="model.reasoningEfforts.length > 0" class="mx-card-efforts">
          <span class="mx-card-efforts-label">思考档位</span>
          <div class="mx-efforts">
            <span v-for="effort in model.reasoningEfforts" :key="effort" class="mx-effort">{{ effort }}</span>
          </div>
        </div>

        <div class="mx-card-foot">
          <div class="mx-caps">
            <span v-if="model.supportsReasoning" class="mx-cap is-reasoning">推理</span>
            <span v-if="model.supportsVision" class="mx-cap is-vision">视觉</span>
            <span v-if="model.supportsToolCalls" class="mx-cap">工具</span>
            <span v-if="!model.supportsReasoning && !model.supportsVision && !model.supportsToolCalls" class="mx-cap">文本</span>
          </div>
          <button type="button" class="mx-btn" @click="emit('test', model)">
            <MessageSquareText :size="12" :stroke-width="1.8" />
            测对话
          </button>
        </div>
      </article>
    </div>
  </div>
</template>

<style scoped src="../shared.css"></style>

<style scoped>
.mx-card-scroll {
  flex: 1;
  min-height: 0;
  overflow: auto;
}

.mx-cards {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 10px;
  padding: 14px;
}

@media (max-width: 1180px) {
  .mx-cards {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
}

@media (max-width: 920px) {
  .mx-cards {
    grid-template-columns: minmax(0, 1fr);
  }
}

.mx-card {
  display: flex;
  flex-direction: column;
  gap: 9px;
  min-width: 0;
  padding: 13px 14px;
  border: 1px solid var(--border-default);
  border-radius: 8px;
  background: var(--bg-surface);
  transition: border-color 0.12s ease, background 0.12s ease;
}

.mx-card:hover {
  border-color: var(--border-strong);
  background: var(--bg-subtle);
}

.mx-card:hover .mx-copy,
.mx-card:focus-within .mx-copy {
  opacity: 1;
}

.mx-card-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}

.mx-card-desc {
  display: -webkit-box;
  overflow: hidden;
  min-height: 32px;
  color: var(--text-muted);
  font-size: 12px;
  line-height: 1.45;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
}

.mx-card-specs {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 6px;
  padding: 8px 10px;
  border-radius: 6px;
  background: var(--bg-sunken);
}

.mx-card-specs.is-two-col {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}

.mx-card-spec-label {
  color: var(--text-faint);
  font-size: 11px;
}

.mx-card-spec-value {
  overflow: hidden;
  margin-top: 1px;
  color: var(--text-strong);
  font-family: var(--font-mono);
  font-size: 12px;
  font-weight: 600;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.mx-card-efforts {
  display: flex;
  align-items: center;
  gap: 6px;
  min-height: 20px;
}

.mx-card-efforts-label {
  flex-shrink: 0;
  color: var(--text-faint);
  font-size: 11px;
}

.mx-card-foot {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  padding-top: 2px;
}
</style>
