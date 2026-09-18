import { defineConfig, loadEnv } from 'vite'
import vue from '@vitejs/plugin-vue'
import { fileURLToPath, URL } from 'node:url'

// Vite 构建配置 - JobLens 前端
export default defineConfig(({ mode }) => {
  const env = loadEnv(mode, process.cwd(), '')
  const backendProxyTarget = env.VITE_BACKEND_PROXY_TARGET || 'http://localhost:6999'

  return {
    // 生产部署在 ink 反代的 /joblens/ 前缀下（inkfront OpenResty 只暴露 /joblens 一个入口）。
    base: '/joblens/',

    plugins: [vue()],

    // 路径别名: @ → ./src
    resolve: {
      alias: {
        '@': fileURLToPath(new URL('./src', import.meta.url))
      }
    },

    // 开发服务器配置
    server: {
      port: 3000,
      proxy: {
        '/api': {
          target: backendProxyTarget,
          changeOrigin: true
        },
        '/auth': {
          target: backendProxyTarget,
          changeOrigin: true
        },
        // 前端 SITE_BASE=/joblens/ 时请求走带前缀路径；生产由 nginx
        // 重写前缀后反代（nginx/container.conf 的 /joblens/auth、/joblens/api/v2），
        // dev 缺这两条会落到 SPA fallback（HTML）→ 鉴权初始化 503。
        '/joblens/auth': {
          target: backendProxyTarget,
          changeOrigin: true,
          rewrite: (path) => path.replace(/^\/joblens/, '')
        },
        '/joblens/api': {
          target: backendProxyTarget,
          changeOrigin: true,
          rewrite: (path) => path.replace(/^\/joblens/, '')
        }
      }
    },

    // 生产构建配置
    build: {
      target: 'es2020',
      minify: 'terser',
      // 输出目录
      outDir: 'dist',
      // chunk 拆分策略
      rollupOptions: {
        output: {
          manualChunks: {
            'element-plus': ['element-plus'],
            'echarts': ['echarts'],
            'vue-vendor': ['vue', 'vue-router']
          }
        }
      }
    }
  }
})
