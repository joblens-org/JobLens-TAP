# JobLens 认证模式与 SQLite 存储契约（v1 冻结 + v2 变更注记）

> **契约 v2 变更（2026-09-19，公网收敛）**：
> - `share_tokens` 实体废弃：Go 侧读写代码已删除，**DDL 保留**以兼容 Python 基线（Phase 5 清理；
>   生产库中该表保持为空）。统一的用户级访问令牌见 `agent-tokens`（物理表 `agent_tokens`）。
> - 认证中间件改为 **fail-closed**：除 `/health`、`/api/v2/joblens/health`、`/ready`、
>   `/api/v2/joblens/ready`、`/data/*`（TAPAuth）、`/auth/*`、`/api/v2/agent/*`（令牌校验）外，
>   全部路径要求有效会话（401 `No valid session`）。
> - TAP 数据面 `/data/timeseries` 需 Bearer 访问令牌 + IP 白名单（`TAP_TIMESERIES_ALLOWED_CIDRS`）。
>
> 权威来源（v2）：`backend/internal/vizapi/csrf.go`、`backend/internal/middleware/tapauth.go`。

> 权威来源（v1 细节）：`legacy/backend/` Python 参考实现快照。引用 `文件:行号` 相对 `legacy/backend/`。
> 配套 HTTP 面契约见 `docs/contracts/http-api.md`。

## 1. 认证模式矩阵

合法取值 6 个（`VALID_AUTH_MODES`，config/__init__.py:19）：disabled、dev、external_ticket、
legacy_compat、oidc、passwd。其中 external_ticket 与 legacy_compat **行为完全等价**（同组校验
config/__init__.py:358-368、同组 401 判定 api/joblens.py:60），故按行为归为 5 类。
环境变量 `JOBLENS_AUTH_MODE`（默认 disabled），非法值启动即 RuntimeError（config/__init__.py:23-31）。
`GET /auth/mode` 对前端报告时 disabled 映射为 dev（auth/routes.py:57-59）。

| 模式 | 适用场景 | 校验流程 | 失败行为 |
|---|---|---|---|
| disabled | 本机/容器内调试 | 不认证；所有请求视为 `anonymous`，is_admin=False（auth/state.py:95-106）| — |
| dev | 受控内网测试 | 不认证；所有请求视为 `dev-user`，is_admin=True（auth/state.py:85-92）| — |
| external_ticket / legacy_compat | 对接 fastink 门户 SSO | 302 到 IdP（launch 模板+state+redirect 参数）→ 回调携 ticket → POST exchange_url 换身份（头 `X-FastINK-Service-Secret`，要求 `status=="S00"`，verify=False）→ 建 session（auth/routes.py:111-153,203-249）| 回调 state 无效 400；ticket 交换失败 401；业务端点无 session 401（api/joblens.py:60-62）|
| oidc | 标准 OIDC IdP | authorization code + PKCE(S256) public client：存 state/verifier/nonce → 302 到 authorization_endpoint → 回调消费 state → code 换 token → ID token RS256 验签（强制 exp/iss/aud/sub）+ nonce 比对 → admin 由 groups∩`JOBLENS_AUTH_OIDC_ADMIN_GROUPS` 决定（auth/oidc.py:32-187,120-135）| state 无效/过期 400；验签/nonce 失败、缺用户名 401；discovery/JWKS 缓存 300s（oidc.py:29）|
| passwd | 无 SSO 的独立部署 | `POST /auth/passwd/login`：admin 用 scrypt 哈希校验，否则按 access code（哈希遍历比对）→ 建 session；登录防爆破（auth/passwd.py:425-450,211-297）| 凭证错误 401 并计失败；同 key 连续 5 次失败锁 900s → 429；跨 Origin 提交 403 |

> **TLS 现状（2026-11 已确认）**：`external_ticket` 票据交换与远端用户组查询沿用
> legacy `verify=False`。交换端点使用 ink 证书并以 IP 访问，当前无法提供匹配的
> CA/SNI；这是部署约束下的已知接受风险。若端点未来可提供可验证证书，应改为
> 校验证书（CA/SNI），而不是继续无条件跳过。

**启动校验**（`validate_auth_config`，config/__init__.py:302-369；lifespan 调用 app/main.py:258）：
- disabled：绑定 HOST 非 localhost → 拒绝启动（config/__init__.py:314-322）。
- dev：允许任意绑定，仅告警（:324-332）。
- external_ticket/legacy_compat：SERVICE_SECRET、EXCHANGE_URL、LAUNCH_URL_TEMPLATE 必填 +
  COOKIE_SECURE=true（:358-368）。
- oidc：ISSUER/CLIENT_ID/REDIRECT_URI 必填 + COOKIE_SECURE=true（:334-345）。
- passwd：COOKIE_SECURE=true；ADMIN_PASSWORD 未配置仅告警（首次启动随机生成并一次性打印，
  :347-356；种子逻辑 auth/passwd.py:166-205）。
- lifespan 另做：passwd 种子 admin、TAP 连通性（失败仅告警）、集群映射校验（失败中止，
  app/main.py:251-280）。

## 2. 凭证存储与生命周期

所有凭证共用一个 SQLite 文件：`DB_PATH`（默认 `/var/lib/fastink/joblens.db`），`SQLITE_DB_PATH`
可覆盖（config/__init__.py:197-199；auth/state.py:145-151）。连接统一 WAL + synchronous=NORMAL +
busy timeout 10s（auth/state.py:130-139；auth/passwd.py:102-110；db/monitor_db.py:56-66）。

| 凭证 | 存储 | 生成 | TTL / 生命周期 | 撤销与单次性 |
|---|---|---|---|---|
| session | `joblens_sessions` 行 | `token_urlsafe(32)`（auth/state.py:265）| `JOBLENS_AUTH_SESSION_TTL_SECONDS` 默认 28800s（config/__init__.py:94-95）；懒过期：读取时过期即删（:307-313）| `POST /auth/logout` 删除行+清双 cookie（auth/routes.py:192-200）；改 admin 密码后删当前 session（auth/passwd.py:498-499）|
| CSRF token | session 行内 `csrf_token` 列 | `token_urlsafe(32)`，随 session 创建 | `GET /auth/csrf` 每次调用**轮换**（单条 UPDATE，auth/state.py:318-338）；前端获取后立即更新内存值，精确 CSRF 403 时共享刷新并最多重试一次 | 随 session 删除；校验 compare_digest（:340-360）|
| login_state（external 回跳） | `joblens_login_states` 行 | `token_urlsafe(32)`（:374）| 固定 5 分钟（:376）| 单次消费：BEGIN IMMEDIATE 读+删原子（:396-425）；过期/缺失 → 400 |
| OIDC state/verifier/nonce | `joblens_oidc_states` 行 | 三者均 token_urlsafe（32/48/24）（:212-215）| 固定 300s（:210）| 单次消费：匹配即删（:238-262）|
| 用户密码（passwd） | `auth_users.password_hash` | scrypt(N=2^14,r=8,p=1,dklen=32)，格式 `scrypt$N$r$p$salt_b64$hash_b64`（auth/passwd.py:37-62）| 永久；`PUT /auth/admin/password` 覆盖（new ≥10 字符，:225-238）| 改密成功即删当前 session（:498-499）|
| access code（分发密码） | `auth_access_codes`，**只存哈希** | 明文 `jl_`+`token_urlsafe(18)`，创建时一次性返回（:252,476）| `ttl_hours` 可选（≤8760h），NULL=永不过期（:253-256）| revoke 置位（:312-318）；活跃上限 50 个（:377,459-463）|
| 登录防爆破 | `auth_login_throttle` | — | 锁定 900s（:88）| 成功登录清零（:363-365）|
| share token | `share_tokens` | `token_urlsafe(32)`（db/monitor_db.py:397）| `JOBLENS_SHARE_TTL_HOURS` 默认 168h（config/__init__.py:152-153）；有效性=未撤销且 expires_at>now（ISO8601 字典序比较，share/service.py:31-44）| 幂等：同 (cluster,job,groups,creator) 未过期先复用（monitor_db.py:384-395）|
| agent token | `agent_tokens`（用户级单行） | `token_urlsafe(32)`（:444） | `JOBLENS_AGENT_TOKEN_TTL_HOURS` 默认 720h（config/__init__.py:156-157） | 轮换即覆盖旧 token（旧立即失效，:446-462）；DELETE 置 revoked=1（:491-495）|

## 3. SQLite 全表 DDL 摘要（共 10 表）

**业务库（db/monitor_db.py:76-152，`_initialize_database` 建表+迁移）**

| 表 | 列 | 索引/约束 | 迁移列 |
|---|---|---|---|
| job_monitor_records | id PK AI, owner, jobId, cluster_name, nodeIp, startTime, monitorStartTime, created_at | idx_username(owner)；idx_owner_jobid_cluster(owner,jobId,cluster_name)（:105-106）| cluster_name（:97-99）、user_groups TEXT DEFAULT ""（:100-102）|
| joblens_dashboards | id PK AI, uid UNIQUE, title, config, owner DEFAULT '', is_public INT 0, version INT 1, created_at, updated_at（:109-121）| uid UNIQUE | — |
| share_tokens | id PK AI, token UNIQUE, cluster_name, job_id, user_groups DEFAULT '[]', created_by, created_at, expires_at, revoked INT 0, access_count INT 0, last_accessed_at（:123-137）| token UNIQUE | — |
| agent_tokens | username PK, token UNIQUE, user_groups DEFAULT '[]', created_at, expires_at, revoked INT 0, last_used_at（:139-149）| 双 UNIQUE | — |

**认证库（auth/state.py:153-195；auth/passwd.py:116-151；同库不同表）**

| 表 | 列 | 索引 |
|---|---|---|
| joblens_sessions | session_id PK, user_json, csrf_token, expires_at REAL（state.py:156-163）| idx_sessions_expires（:164-167）|
| joblens_login_states | state PK, next_path, expires_at REAL（:169-176）| idx_login_states_expires（:177-180）|
| joblens_oidc_states | state PK, code_verifier, nonce, next_path, expires_at REAL（:182-191）| idx_oidc_states_expires（:192-195）|
| auth_users | username PK, password_hash, permissions(JSON), created_at REAL, updated_at REAL（passwd.py:117-127）| — |
| auth_access_codes | id PK AI, code_hash UNIQUE, label, permissions(JSON), linked_username, created_by, created_at REAL, expires_at REAL, revoked INT 0（:128-142）| code_hash UNIQUE |
| auth_login_throttle | key PK, fails INT 0, locked_until REAL（:143-151）| — |

`user_json` 结构 = UserIdentity.to_dict()：`{username, permissions[], groups[], identity[], is_admin}`
（auth/state.py:75-82）；is_admin 持久化后直接信任（from_mapping :60-73）。

## 4. 双写 / 互操作约束（灰度期约定）

以下标记【代码事实】的来自 legacy 快照；标记【合并约定】的为 Phase 0 契约决策，源码无对应实现：

- 【代码事实】所有表 `CREATE TABLE IF NOT EXISTS` + 按需 `ALTER TABLE` 迁移，Python 进程启动时
  各自初始化（monitor_db.py:76-152；state.py:153-195；passwd.py:116-151）——schema 无版本表。
- 【代码事实】WAL 模式支持一写多读并发；写路径用 BEGIN IMMEDIATE 串行化（login/oidc state 消费、
  access code 创建、防爆破计数）。
- 【合并约定】灰度期 Python 保持**单写**（session/token/记录全部经由 Python 端点写入），Go 服务
  **只读**同一 SQLite 文件（业务查询走 WAL 快照）；Go 不得执行任何 DDL/INSERT/UPDATE/DELETE。
- 【合并约定】diftest 期间以 Python 库为基准快照，Go 读结果必须与 Python 读结果逐行一致
  （含 user_json 反序列化语义、ISO8601 字典序时间比较、canonical user_groups JSON）。
- 【合并约定】切换单写方前必须停 Python 写入并检查 WAL checkpoint；【未验证】生产是否已有
  多实例部署（源码注释声明多 worker 安全，state.py:109-115）。

## 5. 关键默认值速查（diftest 环境）

| 项 | 默认 | 出处 |
|---|---|---|
| session TTL | 28800s | config/__init__.py:94-95 |
| cookie Secure | true | config/__init__.py:88-91 |
| login_state TTL | 300s（5min） | auth/state.py:376 |
| oidc state TTL | 300s | auth/state.py:210 |
| 防爆破 | 5 次失败锁 900s | auth/passwd.py:87-88 |
| access code 上限 | 50 活跃 | auth/passwd.py:377 |
| share token TTL | 168h | config/__init__.py:152-153 |
| agent token TTL | 720h | config/__init__.py:156-157 |
| DB 路径 | /var/lib/fastink/joblens.db | config/__init__.py:197-199 |
