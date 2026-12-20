ARG NODE_VERSION=20-alpine
ARG NGINX_VERSION=1.27-alpine

FROM node:${NODE_VERSION} AS build
WORKDIR /app

COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci

COPY frontend/ ./
RUN npm run build

FROM nginx:${NGINX_VERSION} AS runtime

# nginx 官方镜像的 /docker-entrypoint.d/20-envsubst-on-templates.sh 会在启动时
# 用 envsubst 渲染 /etc/nginx/templates/*.template 到 /etc/nginx/conf.d/。
# NGINX_ENVSUBST_FILTER 限定只替换 BACKEND_UPSTREAM，避免误吃 nginx 配置里的 $host 等变量。
# BACKEND_UPSTREAM 默认 joblens-backend:8000（前后端同机/同 compose 网络）；
# 前后端分机时由 deploy 侧覆盖为后端机 IP:8000。
ENV BACKEND_UPSTREAM=joblens-backend:8000 \
    NGINX_ENVSUBST_FILTER=BACKEND_UPSTREAM

COPY nginx/container.conf /etc/nginx/templates/default.conf.template
COPY --from=build /app/dist /usr/share/nginx/html

# 运行时配置：容器启动时按部署仓注入的 JOBLENS_API_BASE_URL 渲染
# /usr/share/nginx/html/runtime-config.js；未设置/非法时保留构建产物中的缺省文件。
COPY nginx/render-runtime-config.sh /docker-entrypoint.d/15-render-runtime-config.sh
RUN chmod +x /docker-entrypoint.d/15-render-runtime-config.sh

EXPOSE 8080
CMD ["nginx", "-g", "daemon off;"]
