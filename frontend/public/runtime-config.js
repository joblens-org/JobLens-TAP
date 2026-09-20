// 缺省运行时配置：开发服务器与未注入环境变量时使用。
// 部署容器启动时由 /docker-entrypoint.d/15-render-runtime-config.sh 按部署仓注入的
// JOBLENS_API_BASE_URL 覆盖本文件；未设置/非法时保留本值。
window.__JOBLENS_RUNTIME_CONFIG__ = { apiBaseUrl: '/joblens/api/v2' };
