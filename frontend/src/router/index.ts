import { createRouter, createWebHistory, type RouteRecordRaw } from 'vue-router'
import { useAuth } from '@/composables/useAuth'
import { startOidcLogin } from '@/api/auth'
import { adminOverviewEnabled } from '@/domain/featureFlags'

/**
 * 路由定义 - JobLens 前端
 *
 * 路由结构:
 *   /               → 重定向到 /joblens
 *   /login           → 登录页（SSO 重定向入口）
 *   /joblens         → JobLens 布局壳（内部嵌套子路由）
 *   /joblens/detail  → 作业详情页
 */

// 懒加载路由组件
const LoginPage = () => import('@/views/Login.vue')
const ErrorPage = () => import('@/views/ErrorPage.vue')
const JoblensLayout = () => import('@/views/joblens/index.vue')
const JobListPage = () => import('@/views/joblens/joblist/index.vue')
const JobDetailPage = () => import('@/views/joblens/detail/index.vue')
const JobDebugPage = () => import('@/views/joblens/detail/DebugView.vue')
const DashboardLayoutEditorPage = () => import('@/views/joblens/DashboardLayoutEditor.vue')

const routes: RouteRecordRaw[] = [
  {
    path: '/',
    redirect: '/joblens'
  },
  {
    path: '/login',
    name: 'Login',
    component: LoginPage,
    meta: {
      title: 'Login - JobLens',
      public: true
    }
  },
  {
    path: '/error/:code',
    name: 'ErrorPage',
    component: ErrorPage,
    props: (route) => ({
      errorCode: Number(route.params.code) || 500,
      errorMessage: (route.query.message as string) || ''
    }),
    meta: {
      title: 'Error - JobLens',
      public: true
    }
  },
  {
    path: '/joblens',
    component: JoblensLayout,
    children: [
      {
        path: 'admin/overview',
        name: 'AdminOverview',
        component: () => import('@/views/joblens/admin/index.vue'),
        meta: { title: '资源与作业总览', requireAdmin: true }
      },
      {
        path: '',
        name: 'JobList',
        component: JobListPage,
        meta: {
          title: 'Job List'
        }
      },
      {
        path: 'detail',
        name: 'JobDetail',
        component: JobDetailPage,
        meta: {
          title: 'Job Detail'
        }
      },
      {
        // 集群总览页：数据授权走会话两级语义（用户级=授权范围 / 管理员级=全集群）
        path: 'overview',
        name: 'ClusterOverview',
        component: () => import('@/views/joblens/overview/index.vue'),
        meta: {
          title: 'Cluster Overview'
        }
      },
      {
        // 管理员调试页：集中展示流状态/元数据/实体统计等诊断信息
        path: 'debug',
        name: 'JobDebug',
        component: JobDebugPage,
        meta: {
          title: 'Job Debug',
          requireAdmin: true
        }
      },
      {
        path: 'dashboard-layout',
        name: 'DashboardLayout',
        component: DashboardLayoutEditorPage,
        meta: {
          title: 'Dashboard Layout'
        }
      }
    ]
  },
  {
    path: '/admin/access-codes',
    name: 'AccessCodes',
    component: () => import('@/views/AccessCodesView.vue'),
    meta: {
      title: 'Access Codes - JobLens',
      requireAdmin: true
    }
  },
  {
    // 404 兜底路由 - 捕获所有未匹配的路径
    path: '/:pathMatch(.*)*',
    name: 'NotFound',
    component: ErrorPage,
    props: { errorCode: 404, errorMessage: 'Page not found' },
    meta: {
      title: '404 - JobLens',
      public: true
    }
  }
]

const router = createRouter({
  // 路由表 path 已含 /joblens 前缀，故 history base 用默认 '/'，不传 Vite BASE_URL。
  // 若传 '/joblens'，router 会先剥离前缀再匹配（/joblens/detail → /detail），与带前缀的
  // 路由表不符导致 detail 等子路由落到 404。Vite base(/joblens/)只管静态资源，与此解耦。
  history: createWebHistory(),
  routes
})

let authInitialized = false
const auth = useAuth()

router.beforeEach(async (to) => {
  // 资源与作业总览尚未调试完成：开关关闭时屏蔽直接访问，重定向回作业列表。
  // 前端入口（AppHeader 菜单项）同样受该开关控制。
  if (to.name === 'AdminOverview' && !adminOverviewEnabled) {
    return { path: '/joblens' }
  }

  if (to.meta.public === true) {
    return true
  }

  if (to.meta.requireAdmin === true) {
    // 管理页需要已初始化的认证状态才能判断 isAdmin
    try {
      await auth.initialize()
      authInitialized = true
    } catch {
      authInitialized = false
    }
    if (!auth.isAdmin.value) {
      return { path: '/login', query: { next: to.fullPath } }
    }
    return true
  }

  if (authInitialized && auth.isAuthenticated.value) {
    return true
  }

  try {
    await auth.initialize()
    authInitialized = true
    return true
  } catch (err) {
    if (!(err instanceof Error)) {
      throw err
    }
    authInitialized = false

    // 仅外部认证模式跳转 SSO；dev/disabled 模式下该端点返回 501，改为跳错误页
    const mode = auth.authMode.value
    if (mode === 'external_ticket' || mode === 'legacy_compat') {
      auth.login(to.fullPath)
      return false
    }
    if (mode === 'oidc') {
      startOidcLogin(to.fullPath)
      return false
    }
    if (mode === 'passwd') {
      return { path: '/login', query: { next: to.fullPath } }
    }

    return {
      path: '/error/503',
      query: { message: 'Authentication initialization failed. Please check the backend service.' }
    }
  }
})

export default router
