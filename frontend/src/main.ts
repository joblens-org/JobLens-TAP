import { createApp } from 'vue'
import ElementPlus from 'element-plus'
import 'element-plus/dist/index.css'
import * as ElementPlusIconsVue from '@element-plus/icons-vue'
import App from './App.vue'
import router from './router'
import './styles/global.css'

// 创建 Vue3 应用实例
const app = createApp(App)

// 注册 Element Plus 组件库
app.use(ElementPlus, {
  // 界面文案统一英文，使用 Element Plus 默认英文语言包
})

// 注册 Vue Router
app.use(router)

// 全局注册所有 Element Plus 图标组件
for (const [key, component] of Object.entries(ElementPlusIconsVue)) {
  app.component(key, component)
}

// 挂载应用到 #app
app.mount('#app')