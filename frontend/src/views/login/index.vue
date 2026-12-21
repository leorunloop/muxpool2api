<script setup lang="ts">
import { Eye, EyeOff, LoaderCircle, Lock, Moon, Sun, User } from 'lucide-vue-next'
import { onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { clearRememberedPassword, getRememberedPassword } from '@/api/session'
import { useAuthDialog } from '@/composables/useAuthDialog'
import { readRaw, storageKeys, writeRaw } from '@/lib/storage'
import { useAppStore } from '@/stores/app'

const route = useRoute()
const router = useRouter()
const app = useAppStore()
const { busy, errorMessage, clearError, submitLogin } = useAuthDialog()

const remember = ref(readRaw(storageKeys.rememberLogin, 'local') === '1')
const password = ref(
  remember.value
    ? getRememberedPassword()
    : '',
)
const showPassword = ref(false)
const passwordInputRef = ref<HTMLInputElement | null>(null)

watch(remember, (checked) => {
  writeRaw(storageKeys.rememberLogin, checked ? '1' : '0', 'local')
  if (!checked) {
    clearRememberedPassword()
  }
})

function toggleTheme(): void {
  app.setColorMode(app.isDark ? 'light' : 'dark')
}

onMounted(() => {
  clearError()
  passwordInputRef.value?.focus()
})

async function onSubmit(): Promise<void> {
  const ok = await submitLogin(password.value, remember.value)
  if (!ok) {
    passwordInputRef.value?.focus()
    return
  }
  const rawRedirect = typeof route.query.redirect === 'string'
    ? route.query.redirect
    : ''
  const target = rawRedirect.startsWith('/') && !rawRedirect.startsWith('/login')
    ? rawRedirect
    : '/overview'
  await router.replace(target)
}
</script>

<template>
  <div class="login-page">
    <header class="login-topbar">
      <button
        type="button"
        class="login-theme-btn"
        :aria-label="app.isDark ? '切换为浅色主题' : '切换为深色主题'"
        @click="toggleTheme"
      >
        <component :is="app.isDark ? Sun : Moon" :size="14" :stroke-width="1.8" />
        <span>{{ app.isDark ? '浅色' : '深色' }}</span>
      </button>
    </header>

    <main class="login-main">
      <div class="login-shell">
        <div class="login-brand">
          <div class="login-brand-mark" aria-hidden="true">
            m
          </div>
          <div class="login-brand-text">
            <span class="login-brand-name">muxpool2api</span>
            <p class="login-brand-sub">
              管理控制台
            </p>
          </div>
        </div>

        <section class="login-card" aria-label="控制台登录">
          <form class="login-form" @submit.prevent="onSubmit">
            <div class="login-field">
              <label for="login-username" class="login-label">账号</label>
              <div class="login-input-wrap is-readonly">
                <User :size="14" :stroke-width="1.8" class="login-input-icon" aria-hidden="true" />
                <input
                  id="login-username"
                  name="username"
                  type="text"
                  value="admin"
                  readonly
                  tabindex="-1"
                  aria-readonly="true"
                  autocomplete="username"
                  class="login-input mp-mono"
                >
              </div>
            </div>

            <div class="login-field">
              <label for="login-password" class="login-label">密码</label>
              <div class="login-input-wrap" :class="{ 'is-error': Boolean(errorMessage) }">
                <Lock :size="14" :stroke-width="1.8" class="login-input-icon" aria-hidden="true" />
                <input
                  id="login-password"
                  ref="passwordInputRef"
                  v-model="password"
                  name="password"
                  :type="showPassword ? 'text' : 'password'"
                  autocomplete="current-password"
                  placeholder="请输入面板密码"
                  :disabled="busy"
                  class="login-input"
                  @input="errorMessage && clearError()"
                >
                <button
                  type="button"
                  class="login-eye-btn"
                  tabindex="-1"
                  :aria-label="showPassword ? '隐藏密码' : '显示密码'"
                  @click="showPassword = !showPassword"
                >
                  <component :is="showPassword ? EyeOff : Eye" :size="14" :stroke-width="1.8" />
                </button>
              </div>
            </div>

            <label class="login-remember">
              <input
                v-model="remember"
                type="checkbox"
                class="login-checkbox"
                :disabled="busy"
              >
              <span>记住密码</span>
            </label>

            <p v-if="errorMessage" class="login-error" role="alert">
              {{ errorMessage }}
            </p>

            <button
              type="submit"
              class="login-submit"
              :disabled="busy || password.trim() === ''"
            >
              <LoaderCircle v-if="busy" :size="14" class="mp-spin" aria-hidden="true" />
              <span>{{ busy ? '登录中…' : '登录' }}</span>
            </button>
          </form>
        </section>

        <p class="login-footnote">
          {{ remember ? '已开启记住密码，将自动回填密码并在本地保持登录状态（取消勾选即清除）。' : '登录状态仅保存在当前标签页，关闭标签页后需重新验证。' }}
        </p>
      </div>
    </main>
  </div>
</template>

<style scoped>
.login-page {
  min-height: 100dvh;
  width: 100%;
  display: flex;
  flex-direction: column;
  background: var(--bg-canvas);
  color: var(--text-primary);
}

.login-topbar {
  display: flex;
  justify-content: flex-end;
  padding: 16px 24px 0;
}

.login-theme-btn {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 30px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid var(--border-default);
  background: var(--bg-surface);
  color: var(--text-secondary);
  font-size: 12px;
  cursor: pointer;
  transition: background-color 0.15s ease, color 0.15s ease, border-color 0.15s ease;
}

.login-theme-btn:hover {
  background: var(--bg-hover);
  color: var(--text-primary);
  border-color: var(--border-strong);
}

.login-main {
  flex: 1;
  display: grid;
  place-items: center;
  padding: 24px 16px 64px;
}

.login-shell {
  width: 100%;
  max-width: 368px;
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.login-brand {
  display: flex;
  align-items: center;
  gap: 12px;
  padding: 0 2px;
}

.login-brand-mark {
  display: grid;
  place-items: center;
  width: 36px;
  height: 36px;
  border-radius: 8px;
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
  font-size: 17px;
  font-weight: 600;
  letter-spacing: -0.02em;
  flex-shrink: 0;
}

.login-brand-text {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.login-brand-name {
  font-size: 18px;
  font-weight: 600;
  line-height: 1.2;
  letter-spacing: -0.02em;
  color: var(--text-strong);
}

.login-brand-sub {
  margin: 0;
  font-size: 12px;
  color: var(--text-muted);
}

.login-card {
  border: 1px solid var(--border-default);
  border-radius: 12px;
  background: var(--bg-surface);
  padding: 22px;
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.04);
}

.login-form {
  display: flex;
  flex-direction: column;
  gap: 14px;
}

.login-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.login-label {
  font-size: 12px;
  font-weight: 500;
  color: var(--text-secondary);
}

.login-input-wrap {
  display: flex;
  align-items: center;
  gap: 8px;
  height: 38px;
  padding: 0 11px;
  border-radius: 8px;
  border: 1px solid var(--border-default);
  background: var(--bg-surface);
  transition: border-color 0.15s ease, box-shadow 0.15s ease;
}

.login-input-wrap:focus-within:not(.is-readonly) {
  border-color: var(--accent-ink);
  box-shadow: 0 0 0 2px color-mix(in srgb, var(--accent-ink) 14%, transparent);
}

.login-input-wrap.is-readonly {
  background: var(--bg-subtle);
  cursor: not-allowed;
  user-select: none;
}

.login-input-wrap.is-error {
  border-color: var(--red);
}

.login-input-icon {
  color: var(--text-faint);
  flex-shrink: 0;
}

.login-input {
  flex: 1;
  min-width: 0;
  height: 100%;
  border: 0;
  background: transparent;
  color: var(--text-primary);
  font-size: 13px;
  outline: none;
}

.login-input::placeholder {
  color: var(--text-faint);
}

.login-input-wrap.is-readonly .login-input {
  color: var(--text-muted);
  cursor: not-allowed;
  pointer-events: none;
}

.login-eye-btn {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 24px;
  height: 24px;
  border: 0;
  border-radius: 4px;
  background: transparent;
  color: var(--text-faint);
  cursor: pointer;
  flex-shrink: 0;
}

.login-eye-btn:hover {
  color: var(--text-primary);
}

.login-remember {
  display: inline-flex;
  align-items: center;
  gap: 8px;
  width: fit-content;
  font-size: 12px;
  color: var(--text-secondary);
  cursor: pointer;
  user-select: none;
}

.login-checkbox {
  width: 14px;
  height: 14px;
  margin: 0;
  accent-color: var(--accent-ink);
  cursor: pointer;
}

.login-error {
  margin: -2px 0 0;
  font-size: 12px;
  line-height: 1.5;
  color: var(--red);
}

.login-submit {
  margin-top: 2px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 6px;
  height: 38px;
  width: 100%;
  border-radius: 8px;
  border: 1px solid var(--accent-ink);
  background: var(--accent-ink);
  color: var(--accent-ink-fg);
  font-size: 13px;
  font-weight: 500;
  cursor: pointer;
  transition: opacity 0.15s ease, background-color 0.15s ease;
}

.login-submit:hover:not(:disabled) {
  background: color-mix(in srgb, var(--accent-ink) 88%, var(--bg-surface));
}

.login-submit:disabled {
  opacity: 0.45;
  cursor: not-allowed;
}

.login-footnote {
  margin: 0;
  text-align: center;
  font-size: 12px;
  color: var(--text-faint);
}
</style>
