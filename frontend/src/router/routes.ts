import type { RouteRecordRaw } from 'vue-router'

declare module 'vue-router' {
  interface RouteMeta {
    /** 免登录页：面板密码开启时也能访问 */
    public?: boolean
    /** 独立全屏页：不渲染侧边栏与顶栏外壳 */
    standalone?: boolean
    title?: string
    /** 一屏锁高、卡片内各自滚动的页面 */
    lockedScreen?: boolean
  }
}

export const routes: RouteRecordRaw[] = [
  {
    path: '/',
    redirect: '/overview',
  },
  {
    path: '/overview',
    name: 'overview',
    component: async () => import('@/views/overview/index.vue'),
    meta: { public: true, title: '总览', lockedScreen: true },
  },
  {
    path: '/accounts',
    name: 'accounts',
    component: async () => import('@/views/accounts/index.vue'),
    meta: { title: '账号池', lockedScreen: true },
  },
  {
    path: '/models',
    name: 'models',
    component: async () => import('@/views/models/index.vue'),
    meta: { title: '模型层', lockedScreen: true },
  },
  {
    path: '/keys',
    name: 'keys',
    component: async () => import('@/views/keys/index.vue'),
    meta: { title: 'API Key', lockedScreen: true },
  },
  {
    path: '/usage',
    name: 'usage',
    component: async () => import('@/views/usage/index.vue'),
    meta: { title: '用量', lockedScreen: true },
  },
  {
    path: '/tasks',
    name: 'tasks',
    component: async () => import('@/views/tasks/index.vue'),
    meta: { title: '定时任务', lockedScreen: true },
  },
  {
    path: '/media',
    name: 'media',
    component: async () => import('@/views/media/index.vue'),
    meta: { title: '媒体生成', lockedScreen: true },
  },
  {
    path: '/settings',
    name: 'settings',
    component: async () => import('@/views/settings/index.vue'),
    meta: { title: '设置', lockedScreen: true },
  },
  {
    path: '/agents',
    name: 'agents',
    component: async () => import('@/views/agents/index.vue'),
    meta: { title: '智能体配置', lockedScreen: true },
  },
  {
    path: '/login',
    name: 'login',
    component: async () => import('@/views/login/index.vue'),
    meta: { public: true, standalone: true, title: '登录' },
  },
  {
    path: '/:pathMatch(.*)*',
    name: 'not-found',
    component: async () => import('@/views/not-found/index.vue'),
    meta: { public: true, title: '页面不存在' },
  },
]
