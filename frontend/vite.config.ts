import process from 'node:process'
import { fileURLToPath, URL } from 'node:url'
import tailwindcss from '@tailwindcss/vite'
import vue from '@vitejs/plugin-vue'
import { defineConfig, loadEnv } from 'vite'

/**
 * 后端一级前缀，全部代理至本地隔离后端（默认 18080）。
 * 严禁把默认值指向正式服务的 8790。
 */
const PROXY_PREFIXES = [
  '/panel',
  '/health',
  '/realm',
  '/oauth',
  '/accounts',
  '/codearts',
  '/quwork',
  '/doubaowork',
  '/trae',
  '/v1',
  '/usage',
  '/activity',
  '/tasks',
  '/scheduler',
  '/pricing',
  '/settings',
  '/updates',
  '/proxy',
  '/logs',
  '/agents',
  '/console',
] as const

/** 首屏不引入的重型库：M3 按需加载，这里预留独立 chunk 规则。 */
const LAZY_VENDORS: Array<{ chunk: string, matches: RegExp[] }> = [
  {
    chunk: 'echarts',
    matches: [/\/node_modules\/(?:\.pnpm\/)?[^/]*echarts/, /\/node_modules\/(?:\.pnpm\/)?zrender/],
  },
  {
    chunk: 'hljs',
    matches: [/\/node_modules\/(?:\.pnpm\/)?highlight\.js/],
  },
  {
    chunk: 'vueuse-vendor',
    matches: [/\/node_modules\/(?:\.pnpm\/)?@vueuse(?:\+|\/)core@/],
  },
  {
    chunk: 'motion-vendor',
    matches: [/\/node_modules\/(?:\.pnpm\/)?motion-v@/, /\/node_modules\/(?:\.pnpm\/)?framer-motion/],
  },
  {
    chunk: 'number-flow-vendor',
    matches: [/\/node_modules\/(?:\.pnpm\/)?@number-flow/],
  },
]

/** 首屏必需的框架与 UI 运行时，稳定分包便于长期缓存。 */
const EAGER_VENDORS: Array<{ chunk: string, matches: RegExp[] }> = [
  {
    chunk: 'ui-vendor',
    matches: [
      /\/node_modules\/(?:\.pnpm\/)?(?:lucide-vue-next|vue-sonner)@/,
    ],
  },
  {
    chunk: 'vue-vendor',
    matches: [
      /\/node_modules\/(?:\.pnpm\/)?(?:@vue|vue-router|pinia|vue-demi)@/,
      /\/node_modules\/(?:\.pnpm\/)?@tanstack\/(?:vue-query|query-core)/,
    ],
  },
]

function manualChunks(id: string): string | undefined {
  if (!id.includes('node_modules')) {
    return undefined
  }
  const normalized = id.split('\\').join('/')
  for (const vendor of [
    ...LAZY_VENDORS,
    ...EAGER_VENDORS,
  ]) {
    if (vendor.matches.some(pattern => pattern.test(normalized))) {
      return vendor.chunk
    }
  }
  return undefined
}

export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, process.cwd(), '')
  // 空串等价于未配置：显式判空，避免 ts/strict-boolean-expressions 的隐式转换
  const pick = (value: string | undefined, fallback: string): string => {
    if (value === undefined || value.trim() === '') {
      return fallback
    }
    return value.trim()
  }
  const target = pick(env.VITE_API_TARGET, 'http://127.0.0.1:18080')

  return {
    // 相对路径：Stage 2 挂到 /next/ 子路径时资源不 404
    base: pick(env.VITE_BASE_URL, './'),
    plugins: [
      vue(),
      tailwindcss(),
    ],
    resolve: {
      alias: {
        '@': fileURLToPath(new URL('./src', import.meta.url)),
      },
    },
    server: {
      port: 5173,
      strictPort: false,
      proxy: Object.fromEntries(
        PROXY_PREFIXES.map(prefix => [
          prefix,
          {
            target,
            changeOrigin: true,
            // SSE 长连接：关闭代理侧缓冲与超时，避免事件被攒批或掐断
            ws: false,
            timeout: 0,
            proxyTimeout: 0,
          },
        ]),
      ),
    },
    preview: {
      port: 4173,
      proxy: Object.fromEntries(
        PROXY_PREFIXES.map(prefix => [
          prefix,
          { target, changeOrigin: true },
        ]),
      ),
    },
    build: {
      target: 'es2022',
      sourcemap: false,
      chunkSizeWarningLimit: 500,
      rollupOptions: {
        output: {
          manualChunks,
          // 组件统一为 <dir>/index.vue 后，Rollup 会用通名命名 chunk；
          // 去掉 SFC 编译后缀，避免产物里出现 index.vue_vue_type_script_setup_true_lang-*.js。
          chunkFileNames(chunk) {
            const name = chunk.name.replace(/\.vue_vue_type_script_setup_true_lang$/, '')
            return `assets/${name}-[hash].js`
          },
        },
      },
    },
  }
})
