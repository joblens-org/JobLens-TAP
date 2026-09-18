/// <reference types="vite/client" />

// 环境变量类型声明
interface ImportMetaEnv {
  /** API 基础地址，开发环境指向后端，生产环境使用同源代理 */
  readonly VITE_API_BASE_URL: string
  readonly VITE_BACKEND_PROXY_TARGET: string
}

interface ImportMeta {
  readonly env: ImportMetaEnv
}

interface Window {
  __csrfToken?: string | null
}
