/// <reference types="vite/client" />

// 环境变量类型声明
interface ImportMetaEnv {
  /** API 基础地址，开发环境指向后端，生产环境使用同源代理 */
  readonly VITE_API_BASE_URL: string
  readonly VITE_BACKEND_PROXY_TARGET: string
  /** 资源与作业总览入口开关（可选）：'true'/'false' 显式覆盖，缺省生产屏蔽、开发开放 */
  readonly VITE_ADMIN_OVERVIEW_ENABLED?: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}

interface Window {
  __csrfToken?: string | null
}
