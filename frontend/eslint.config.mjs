import antfu from '@antfu/eslint-config'

export default antfu({
  type: 'app',
  vue: true,
  typescript: {
    tsconfigPath: './tsconfig.json',
  },
  formatters: false,
  stylistic: {
    indent: 2,
    quotes: 'single',
    semi: false,
  },
  ignores: ['dist/**', 'node_modules/**', 'coverage/**', '*.tsbuildinfo', 'eslint.config.mjs'],
}, {
  files: ['**/*.ts', '**/*.vue'],
  rules: {
    // 封装层红线：业务视图不得裸写 localStorage / sessionStorage
    'no-restricted-globals': ['error', {
      name: 'localStorage',
      message: '统一使用 @/lib/storage 或 @vueuse/core 的 useStorage',
    }, {
      name: 'sessionStorage',
      message: '统一使用 @/lib/storage（显式传 local/session）或 @vueuse/core 的 useStorage',
    }],
    // 显式 any 一律视为错误：宁可写 unknown 再收窄
    'ts/no-explicit-any': 'error',
    'vue/component-name-in-template-casing': ['error', 'PascalCase'],
    'vue/multi-word-component-names': 'off',
  },
}, {
  // 封装层自身与测试允许直接触碰底层 API
  files: ['src/api/**/*.ts', 'src/lib/**/*.ts', 'tests/**/*.ts'],
  rules: {
    'no-restricted-globals': 'off',
  },
}, {
  // 业务代码只能走 @/api/http 封装，禁止绕过它直接 import axios
  files: ['src/**/*.ts', 'src/**/*.vue'],
  ignores: ['src/api/**'],
  rules: {
    'no-restricted-imports': ['error', {
      paths: [{
        name: 'axios',
        message: '业务代码禁止直接 import axios，请使用 @/api/http 的 apiGet/apiPost/apiPatch/apiDelete。',
      }],
    }],
  },
})
