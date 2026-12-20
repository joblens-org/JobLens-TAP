# 公网发布前的接口收敛与统一认证设计

> **状态**：已与负责人逐节确认（2026-09-19），进入实施。
> **背景**：JobLens 合并后即将向公网提供服务。原 JobLens-TAP 数据面（13 端点）为内网裸奔契约；share/agent 两套 token 与两套接口并存。无外部第三方消费（joblens_front 为唯一第三方，已合并）。
> **关联**：`docs/contracts/`（五份契约将同步重写）；`docs/superpowers/plans/2026-09-18-joblens-go-merge-phase4.md`（灰度计划，本设计不改变其切流框架）。

## 1. 决策记录（已确认）

| # | 决策 | 备注 |
|---|---|---|
| D1 | 无第三方消费，被删端点可物理删除 | joblens_front 已合并；Grafana 适配为未接线死代码，整体删除 |
| D2 | 删除 TAP：`/ready`、`/data/raw`、`/data/raw/stream`(GET/POST)、`/data/timeseries/stream`、`/data/summary`、`/data/check-job`、`/collect`、`/collect/direct`、`/schema`、`/skill` | 仅保留 `/health` 与 `/data/timeseries` |
| D3 | `/data/timeseries` 定位：供第三方数据面板取数；**Bearer 认证 + IP 白名单**，不做按用户授权 | IP 白名单实现：后端中间件主判 + nginx `allow/deny` 双保险 |
| D4 | 删除 viz：`/joblens/ready`、`/joblens/es_health`；删除 `POST /joblens/share` | 前端未使用前两者 |
| D5 | health 统一：`GET /health` 与 `GET /api/v2/joblens/health` 双路由同 handler；**响应不含 ES 状态**（避免信息暴露） | 前端与监控面板各用其一 |
| D6 | Token 单体系（方案 B）：用户只有一枚**访问令牌**，share 与 agent 共用；分享链接直接嵌用户令牌 + 作业参数 | `share_tokens` 实体废弃 |
| D7 | **保留 `agent` 前缀**：统一 token 面为 `/api/v2/agent/:token/*` | 不用 `/t/` 新前缀 |
| D8 | `/skill` 合并进 agent 面，且文档内容与代码实际接口对齐；`/docs/data-intro*` 迁入 agent 面（不再公开） | |
| D9 | 所有接口加认证：fail-closed 默认保护 + 显式豁免表；TAP 面不允许裸奔 | 豁免：health、`/auth/*`、`/api/v2/agent/*`（token 自证） |

## 2. 最终端点矩阵

| 路径 | 方法 | 认证 | 说明 |
|---|---|---|---|
| `/health` | GET | 免 | 统一健康端点（供监控面板） |
| `/api/v2/joblens/health` | GET | 免 | 同一 handler（供前端） |
| `/data/timeseries` | GET | Bearer 访问令牌 + IP 白名单 | 第三方数据面板取数；403 = IP 拒绝，401 = 凭证无效 |
| `/auth/*`（13 路由） | — | 面内自鉴权 | 登录流程 + session/CSRF 逻辑不变 |
| `/api/v2/joblens/*`（前端面） | — | session cookie | 含 `query_clusters`/`collectors`/`job_opt` 等原公共端点 |
| `/api/v2/agent/:token/collect` | POST | 访问令牌（路径） | 不变 |
| `/api/v2/agent/:token/guide` | GET | 访问令牌（路径） | 内容更新 |
| `/api/v2/agent/:token/skill` | GET | 访问令牌（路径） | **新增**：重写后的 TAP 查询手册 |
| `/api/v2/agent/:token/data-intro` | GET | 访问令牌（路径） | **迁入**（原 `/api/v2/docs/data-intro`） |
| `/api/v2/agent/:token/data-intro/version` | GET | 访问令牌（路径） | **迁入** |
| `/api/v2/agent/:token/jobs/{cluster}/{job}` | GET | 访问令牌（路径） | **迁入**（原 `GET /api/v2/share/:token`） |
| `/api/v2/agent/:token/jobs/{cluster}/{job}/stream` | GET/POST | 访问令牌（路径） | **迁入**（原 `/share/:token/stream`） |
| `/api/v2/agent/:token/jobs/{cluster}/{job}/availability` | GET | 访问令牌（路径） | **迁入**（原 `/share/:token/availability`） |

**保持不变**：`GET/POST/DELETE /api/v2/joblens/agent-token`（管理面，session；概念名"访问令牌"，路径暂不改）。

## 3. Token 模型（方案 B）

- 唯一主动凭证 = `agent_tokens` 表的访问令牌（**物理表名不改**：灰度期与 Python 基线共享 SQLite，改名/删表会破坏互操作；Phase 5 再统一命名）。
- 权限全集：触发采集、查询作业数据、获取 guide/skill/data-intro、生成分享链接。
- 生命周期保持现状：TTL、轮换（upsert）、撤销、`last_used_at`。
- **`share_tokens` 的 Go 读写代码删除**（handler/store 方法/relay 依赖），**DDL 保留**（Python 兼容），Phase 5 清理。
- 既有分享链接失效（无第三方，接受）。

## 4. 分享链路（B）

前端 ShareDialog 改为本地构造分享文本（不再调用服务端创建分享）：

```
Docs:         {apiBase}/agent/{token}/data-intro
Stream:       {apiBase}/agent/{token}/jobs/{cluster}/{job}/stream
Availability: {apiBase}/agent/{token}/jobs/{cluster}/{job}/availability
Legacy JSON:  {apiBase}/agent/{token}/jobs/{cluster}/{job}
```

- 服务端按 token → 用户 → `user_groups` 快照做集群路由与可见性（复用现有 `job_visible_to_user` 逻辑）。
- ShareDialog 增加显著警告 + "轮换令牌"入口；token 值不入日志。
- `POST /agent/:token/share`、`POST /joblens/share`、`createJobShare` 前端 API 删除。

## 5. 认证中间件架构

### 5.1 fail-closed session 中间件（viz 面）
`AuthMiddleware` 重写为**默认拒绝 + 显式豁免**：

- 豁免：`/health`、`/data/`（TAP 面自鉴权）、`/auth/`（面内自鉴权）、`/api/v2/agent/`（token 自鉴权）。
- 其余路径：无有效 session → 401 `{"detail":"No valid session"}`（保持现语义）。
- `disabled`/`dev` 模式保持放行（现有语义）。
- admin 写路径的 CSRF 校验保持（`isAdminAuthPath` 逻辑不变）。

### 5.2 TAP 面中间件（`/data/timeseries`）
- `Authorization: Bearer <token>` → store 校验访问令牌（不存在 401；过期/撤销 401）；成功注入用户上下文。
- IP 白名单：`TAP_TIMESERIES_ALLOWED_CIDRS`（逗号分隔 CIDR，空 = 不限制）；客户端 IP 解析按 `TAP_TRUSTED_PROXIES` 可信代理链取 XFF；白名单外 403。
- nginx 侧对 `/data/timeseries` 加 `allow/deny`（部署配置，双保险）。

### 5.3 agent 面中间件
- 路径 `:token` 统一校验（提取现有 `loadAgentToken` 逻辑）：404 = 不存在，410 = 过期/撤销，并 `TouchAgentToken`。
- `data-intro` 的 ETag/缓存语义保持（Cache-Control 调整：凭证内容 → `private, no-store`）。

## 6. 删除清单（代码级）

| 对象 | 处理 |
|---|---|
| TAP 11 端点路由（D2） | `cmd/joblens/main.go` + `cmd/server/main.go` 同步删除 |
| `handler/raw.go`、`summary.go`、`check.go`、`schema.go`、`collection.go`、`skill.go`、`stream.go`、`stream_loop.go`、`stream_writer.go` | 删除（确认无 viz 面复用） |
| `vizapi/grafana.go` + 测试 | 删除（428+280 行，未接线死代码） |
| `share` 面路由与 share token 读写 | `share.go`/`availability.go`/`relay.go`/`share_stream.go` 重构为 agent token + 路径参数；`store/tokens.go` 删 share 方法（DDL 保留） |
| `POST /joblens/share`、`POST /agent/:token/share` | 删除 |
| `/docs/data-intro*` 公开路由 | 迁入 agent 面 |
| viz `/joblens/ready`、`/joblens/es_health` | 删除 |
| `cmd/server` | 与单体同步收敛（入口保留至 Phase 5 退役） |

## 7. 兼容与灰度

- **Python 基线不改**：difftest 第三方面用例集按新契约重建；删除类断言改为 Go-only 装配测试（`assembly_test` 路由存在性/不存在性断言）。
- 契约重写：`tap-data-plane.md`（13→4 端点）、`agent-api.md`（新路径）、`http-api.md`（认证列）、`auth-storage.md`（share token 废弃）。
- `smoke-joblens.sh` 更新（只测保留端点；`/ready` 移除）。
- `.opencode/skills/joblens-tap-api/SKILL.md` 重写为调 `/agent/{token}/skill`。
- 契约冻结与"只增不删"原则：本变更由负责人决策豁免（无第三方）。

## 8. 安全缓解（B 的必需配套）

- ShareDialog 警告文案 + 一键轮换入口。
- 日志 token 脱敏：现有规则覆盖 `/api/v2/agent/`（已是）；新路径沿用该前缀，无需新增规则。
- nginx：`/agent/` location `access_log off`（已有）；`/data/timeseries` 加 `allow/deny`。
- `Referrer-Policy: no-referrer` 保持；分享页/文档链接不回传 referrer。
- 文档明示："分享链接 = 授权对方以你的身份访问数据（含触发采集）"。

## 9. 实施批次

- **Batch 1（后端）**：认证中间件（fail-closed + TAP Bearer/IP）→ TAP/viz 端点删除 → health 统一 → agent 面扩展（skill/data-intro/jobs 迁入）→ share token 废弃 → Grafana 删除 → 测试更新。
- **Batch 2（前端）**：ShareDialog 改造、`share.ts` 清理、认证流程适配（401→SSO）。
- **Batch 3（文档/测试）**：五份契约、skill 文档、smoke、difftest 用例、README/AGENTS。

## 10. 实施记录（2026-09-19）

**Batch 1（后端）完成**
- TAP 面收敛为 `/health` + `/data/timeseries`；后者挂 `TAPAuth`（Bearer 访问令牌 + IP 白名单，
  `internal/middleware/tapauth.go`；配置 `TAP_TIMESERIES_ALLOWED_CIDRS`/`TAP_TRUSTED_PROXIES`）。
- 统一 health 双入口（`/health`、`/api/v2/joblens/health`，同一 handler，响应 `{"status":"healthy"}`）。
- `AuthMiddleware` 转为 fail-closed（豁免表 `isExemptPath`：health/auth/data/agent）。
- 访问令牌面统一 `/api/v2/agent/:token/`：`AgentTokenAuth` 中间件 + `/collect`、`/guide`、`/skill`、
  `/data-intro(/version)`、`/jobs/{cluster}/{job}(/stream|/availability)`。
- share token 实体废弃：Go 读写删除（DDL 保留）、`POST /joblens/share`、`POST /agent/:token/share`、
  前端 `createJobShare` 删除。
- Grafana 死代码删除；guide 模板与 `api_skill.md` 重写（与代码对齐）；`cmd/server` 同步收敛并接入认证。
- 验证：`go vet ./...` 干净；`go test -short ./...` 23 包全绿。

**Batch 2（前端）完成**
- `ShareDialog` 改为本地构造链接（令牌 + 作业路径）并加显著安全警告；`api/share.ts` 仅保留令牌管理。
- 验证：`npm run build` 通过；`npm run test:unit` 233 tests 通过。

**Batch 3（文档/测试）部分完成**
- 契约 v2：`tap-data-plane.md`、`agent-api.md` 重写；`auth-storage.md`、`http-api.md`、`stream-v2.md`
  加 v2 变更注记；`smoke-joblens.sh` 更新；`.opencode/skills/joblens-tap-api/SKILL.md` 重写。

**遗留（需决策/后续）**
1. `tools/difftest/cases.json` 为契约 v1 用例集，v2 下与 Python 基线不可对拍（认证与路径分叉）——
   需决策：重建可对拍子集（如 agent-token 管理）或整体归档为历史基线。
2. `backend/doc/API.md`、`API_zh.md` 仍描述 v1 13 端点——需同步重写或标注过期。
3. `README.md`、`backend/AGENTS.md` 的入口/端点/认证说明需更新。
4. 部署侧：nginx 对 `/data/timeseries` 配置 `allow/deny`；设置 `TAP_TIMESERIES_ALLOWED_CIDRS`、
   `TAP_TRUSTED_PROXIES`；公网入口透传 `Authorization` 头。
5. 前端 e2e（`smoke.spec.ts`/`capture.spec.ts`）需在真实后端（dev 模式 + ES）回归。
6. Python 基线（`legacy/`）按设计未同步，Phase 5 退役。
