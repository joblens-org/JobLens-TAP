# Agent 面契约（v2，统一令牌版，2026-09-19）

读取、完整性、授权推进、冲突保留与脚本预算的统一规则见 [agent-reading.md](agent-reading.md)。

> **契约 v2 变更**（设计文档 `docs/superpowers/specs/2026-09-19-api-auth-overhaul-design.md`）：
> - `share_tokens` 实体废弃：分享 = 用户访问令牌 + 作业路径，链接由前端本地构造；
> - 数据消费路径迁入 `/api/v2/agent/{token}/jobs/{cluster}/{job}/...`；
> - `/docs/data-intro*` 与 `/skill` 迁入访问令牌面（不再公开）；
> - `/api/v2/agent/*` 全部由 `AgentTokenAuth` 中间件统一校验（404/410），成功后 touch。
>
> 权威来源：`backend/internal/vizapi/{agent.go,agent_auth.go,relay.go,share_stream.go,availability.go}`、
> `backend/internal/viz/share/`。v1 细节见 git 历史。
>
> **采集控制迁移**（2026-10-25，§5）：Spectra 下发给节点 Agent 的采集控制改为「能力协商 + 原生身份选择器」，
> 只有 Agent 明确不具备该能力时才退回旧 `opt=add` 载荷；旧载荷不再携带 Spectra 拼接/哈希出来的内部 ID。
> 权威来源：`backend/internal/service/agent_control.go`、`backend/internal/admin/batches.go`。
>
> **Trigger 统一鉴权（2026-11-21）**：节点 Trigger 自 0.3.8 起鉴权默认开启（fail-closed），能力发现与采集控制请求统一携带 `X-JobLens-Token: <token>` 头；token 来自集群 scheme `extra.trigger_token`（puppet 统一部署到各节点 `/etc/JobLens/secrets.env`）。该集群字段为空时 Spectra 不注入头，兼容未启用鉴权的节点；401/403 按 AgentResponseError 处理，不降级。

## 1. 端点清单（v2 全量）

| # | 方法 | 路径 | 认证 | 请求 | 成功响应 |
|---|------|------|------|------|----------|
| 1 | GET | `/api/v2/joblens/agent-token` | cookie | - | `ok(row\|null)`，`Cache-Control: no-store` |
| 2 | POST | `/api/v2/joblens/agent-token` | cookie | user_groups / is_admin 取 session 快照（忽略 body） | `ok(row)`，no-store；旧 token 立即失效 |
| 3 | DELETE | `/api/v2/joblens/agent-token` | cookie | - | `ok(null)` |
| 4 | POST | `/api/v2/agent/{token}/collect` | 令牌 | body `{cluster_name, job_id}` | `{status:"accepted", message, recorded, note}` |
| 5 | GET | `/api/v2/agent/{token}/guide` | 令牌 | 支持 `If-None-Match` | `text/plain` 指南（有意内嵌 token），no-store；内容 ETag，命中 304 无正文 |
| 6 | GET | `/api/v2/agent/{token}/skill` | 令牌 | - | `text/plain` API 手册（与代码同源，内嵌 token），no-store |
| 7 | GET | `/api/v2/agent/{token}/data-intro` | 令牌 | 支持 `If-None-Match` | 双语字段释义文档：顶层 `zh`/`en`，各含 `intro`/`collection`/`api_usage`/`polling`（ETag；`private, no-store`）；不含 `endpoints`/`fields` 副本 |
| 8 | GET | `/api/v2/agent/{token}/data-intro/version` | 令牌 | 支持 `If-None-Match` | `{"document":"data-intro","version":"<16hex>"}`（`no-cache`） |
| 9 | GET | `/api/v2/agent/{token}/jobs/{cluster}/{job}` | 令牌 | query `from`/`to`（必须成对） | `{job:{cluster_name,job_id}, introduction_url, generated_at, data:{records,pagination}}` |
| 10 | GET/POST | `/api/v2/agent/{token}/jobs/{cluster}/{job}/stream` | 令牌 | query `from,to,collector,max_records`（from/to 同时提供或同时省略，省略=整授权窗口）；`fields` 当前不做投影；POST `{"cursor"}` 仅作兼容形状校验，不推进位置 | NDJSON：meta→records→done（error 帧当前不产生）；`done.cursor` 为空，截断后缩窗重查 |
| 11 | GET | `/api/v2/agent/{token}/jobs/{cluster}/{job}/availability` | 令牌 | - | `{exists, count, job_id, cluster_name}` |
| 12 | GET | `/api/v2/agent/{token}/jobs/{cluster}/{job}/coverage` | 令牌 | query `from`/`to`（可选，必须成对） | `{exists, from, to, count, collectors{<collector>:{from,to,count}}, job_id, cluster_name, authorized_window}` |
| 13 | GET | `/api/v2/agent/{token}/resources/references/observe-long-job.md` | 令牌 | - | 长作业观测模板，`text/markdown`、`no-store`、独立 ETag/304 |
| 14 | GET | `/api/v2/agent/{token}/resources/scripts/joblens_watch.sh` | 令牌 | - | Bash 调度器 watcher，`text/x-shellscript`、`no-store`、独立 ETag/304 |
| 15 | GET | `/api/v2/agent/{token}/resources/scripts/joblens_analyze.py` | 令牌 | - | Python 本地分析助手，`text/x-python`、`no-store`、独立 ETag/304 |
| 16 | POST | `/api/v2/agent/{token}/renew` | 令牌 | - | `{"status":"renewed","expires_at":"<ISO>"}`，no-store |

说明：管理面（#1-#3）成功响应用 envelope `ok()` = `{"data":..., "meta":{}}`，错误用
`err()`；令牌面（#4-#12）用标准 HTTP 语义裸 JSON。

**单一来源约定（内容收敛）**：同一事实只在一处定义，其余位置引用或渲染，避免文档漂移——
- 字段别名与 ES 路径：部署采集器注册表（`internal/model/registry.go`），经 `/guide` 的
  「Registered metric aliases」段渲染；
- Agent 端点清单：路由注册（`internal/vizapi/agent.go`）与 `/skill` 手册；
- 节点采集控制：路由常量、载荷构造、能力判定与缓存/回退判据同源于
  `internal/service/agent_control.go`（`AgentCapabilitiesPath`/`AgentCollectionPath`、
  `buildCollectionPayloads`、`SupportsNativeIdentityControl`、`CapabilityCache`），
  §5 只描述该实现；Trigger 网关仅做边界校验与透传（`trigger/api/routes.py`）；
- 发布基线（`ver-*@<hash>`）：`internal/version`（`version.Baseline`），于渲染 `guide`/`skill`/
  `data-intro` 时注入。

`/data-intro` 曾内嵌 `endpoints`/`fields` 副本（与上述来源漂移），现予以删除。

## 2. Token 模型（统一访问令牌）

- 唯一主动凭证 = 用户级**访问令牌**（物理表 `agent_tokens`，名字保留以兼容 Python 基线，
  Phase 5 再统一命名）。
- **有效性** = 存在 + 未 `revoked` + `expires_at` > 当前 UTC ISO8601（字典序比较）。
- **自续期（#16 renew，2026-11-07 起）**：令牌面唯一写自身有效性的端点。仅在令牌
  当前有效时可达（过期/撤销由 `AgentTokenAuth` 统一 410，过期后无法自救）；
  `expires_at` 推进到 `max(既有值, now+TTL)`（TTL 取创建同款 `AgentTokenTTLHours`，
  不缩短既有值）；不轮换 token 值、不改 `user_groups`/`is_admin` 快照。活跃
  agent 每次续期最多把生命延长一个 TTL，静默闲置超过 TTL 仍失效；用户撤销/
  轮换立即终止续期能力（revoke 恒优先）。
- **统一校验**：`AgentTokenAuth` 中间件对全部 `/api/v2/agent/*` 校验——
  404 `agent token not found` / 410 `agent token expired or revoked`；
  成功后 `touch`（`last_used_at` 滑动，含 stream/availability）。
- **user_groups 快照**：token 创建时固化；数据面一律取令牌快照，忽略请求体，防越权。
- **is_admin 快照**（2026-09-20 起）：管理员会话创建/轮换令牌时固化 `is_admin=1`；
  管理员令牌可跨属主授权（tag 取集群全量、历史窗口以真实属主 grant 为准，语义见
  `job-authorization.md`）。管理员身份撤除后须撤销或轮换令牌方可生效；旧令牌
  迁移后默认 `is_admin=0`，需重新轮换获得管理员能力。
- **分享语义（重要）**：把带令牌的作业链接转发给他人 = 授权对方以你的身份访问数据
  （含触发采集、读取全部历史）；**管理员令牌等价于全库作业的读取与采集权限，
  转发后果严重得多**。撤回方式为撤销/轮换令牌（整枚失效，影响所有已发链接）。
  前端 ShareDialog 必须显著警告；令牌值绝不写入日志（`/api/v2/agent/` 前缀已脱敏）。

## 3. 错误码（令牌面）

| 状态 | 场景 | 响应体（裸 JSON） |
|------|------|--------------------|
| 404 | token 不存在（含已轮换） | `{"error":"agent token not found"}` |
| 410 | 过期或撤销 | `{"error":"agent token expired or revoked"}` |
| 400 | `from`/`to` 未成对 | `{"error":"from and to must be provided together"}` |
| 400 | body 缺 `cluster_name`/`job_id`、非 JSON 对象，或 Condor 裸数字 job_id（collect/读取） | `{"error":"cluster_name and job_id are required"}` 等 |
| 403 | 无已授权 tag | `{"detail":"no authorized tags"}` |
| 422 | 流参数校验（时间窗/collector/max_records）；compat JSON / stream / coverage 的请求窗口与作业授权区间无交集（或 from/to 无法解析） | `{"detail":"..."}` / `{"detail":"requested window is invalid or does not overlap the authorized job window"}` |
| 429 | 并发准入被拒（每 worker 在途上限） | `{"error":"collection busy"}` / `{"detail":"busy"}` + `Retry-After: 2` |
| 502 | 上游失败 | `{"error":"upstream TAP query failed","tap_message":...}` / `{"error":"collection failed","message":...}` 等 |

说明：请求窗口与作业授权区间无交集（`jobs.ErrInvalidJobWindow`，由 compat JSON /
stream / coverage 的窗口裁剪产生）统一返回 **422，不可重试**；应先用 `coverage` 或
用户提供的运行区间确定有效窗口。其余 502 才按上游故障退避重试。

## 4. 数据读取语义（v2）

- **Relay（#9）**：缓存 key 由 v1 的 `token` 改为 `token|cluster|job`（作业不再是令牌的
  绑定属性）；页预算（`PAGE_CAP=20`/墙钟 90s/60s TTL/16 容量/32MiB 单条）与
  `pagination.truncated` 语义不变；失败不缓存。
- **Stream（#10）**：帧契约为 meta/records/done（error 帧当前不产生：参数与上游错误在流
  开始前以 HTTP 4xx/5xx 返回）；准入 subject 取令牌用户名；
  记录固定 `flatten=true`，载荷位于 `fields` 的带点 `data.*` 键，当前不接受字段投影参数。
  `from`/`to` 同时提供或同时省略（省略 = 整个授权窗口，只传其一 → 400）；窗口为闭区间
  `[from,to]`，相邻窗口只在共享端点重复。
  `meta` 帧含 `clusters`（请求 cluster 参数去 tag/去重后的名字列表）、`indices`
  （仅首个选中采集器的通配符索引）、`page_size`（该采集器推荐页大小，**不是单帧记录上限**）、
  `protocol_version`、`cursor_scope`；records 帧记录数受 `max_records` 约束（默认与上限均
  100000，越界 422），可大于 `page_size`。`done` 帧含 `complete`、`truncated`、
  `stop_reason`（完整 `exhausted`；截断 `record_limit` = 页/记录预算或客户端 max_records，
  缩窗有效；`upstream_partial` = wall-clock 预算或上游部分失败）、`returned`、`cursor`（恒空）、
  `failed_clusters`（当前恒 `[]`）。`truncated=true` 可能来自数据量、页/墙钟预算或上游
  部分失败，客户端必须缩小 `from/to` 重新 GET，只消除共享边界时间归一后相同载荷的重复，保留冲突；仍截断应报告不完整，
  不得无限二分。当前实现不提供可用游标续传：POST cursor 只校验兼容请求体。
- **Availability（#11）**：每 tag 单次 terms 聚合（v1 路径合并成果）；无已授权 tag → 403。
  计数窗口为**授权时间窗**（提交时间 ~ 最新确认时刻，`ClampWindow("","")`），
  调度器有效确认或确认实例终结时可推进上界；`exists=false` 只表示该窗口内无命中，也不是
  "作业不在运行"的判定。
- **Coverage（#12）**：同一授权窗口内单次 terms + min/max 聚合，返回窗口内最早/最晚记录
  时间（`@timestamp` min/max）与计数，按采集器拆分并跨 tag 合并（计数相加、取最小/最大包络）。
  该包络不保证中间连续采样，不证明查询覆盖整个生命周期，也不能扩大授权。请求 `from`/`to`
  可选且必须成对；窗口与授权区间无交集 → 422（不可重试）。`exists=false` 时 from/to 为
  `null`、`collectors` 为空对象。
- **data-intro/version**：版本为文档内容 SHA-256 前缀，变更流程与 v1 相同；缓存策略
  由 `public, max-age=3600` 改为 `private, no-store`（凭证内容不公开缓存）。

## 5. 节点 Agent 采集控制（能力协商）

本节是 Spectra 作为客户端**下行**调用节点 Agent（JobLens Trigger + Core）的契约，方向与 §1 #4 的 `collect`
入口相反：那里是 Agent 触发 Spectra，这里是 Spectra 触发节点采集。普通触发
（`service.AgentClient.TriggerAgentCollection`）与管理员批次（`admin.Service.dispatchItem`）共用同一条
构造路径（`buildCollectionPayloads`）与同一条下发路径（`ControlDispatcher.Dispatch`），两者只差重试参数，
不存在第二套身份推导。

### 5.1 能力发现 `GET /joblens/capabilities`

Trigger 的 `capabilities()` 只把 Core 的 `JobRegistry/capabilities` 原样透传，不代 Core 声明能力：
RPC 不可用回 503 `rpc_unavailable`，Core 返回非对象或字段校验失败回 502 `core_response_invalid`。
即「新 Trigger + 旧 Core」不会伪造能力声明，而是一个 503。

Spectra 读取的字段（`parseAgentCapabilities`）：

| 字段 | 类型 | 用途 |
|------|------|------|
| `collection_control_version` | int | **参与判定**：>= 1 |
| `native_identity_selectors` | bool | **参与判定**：必须为 true |
| `inventory_version` | int | 仅解析保留，不参与判定 |
| `job_scope` | string | 仅解析保留（如 `current_local_instances`），不参与判定 |
| `schema_version` | string | 仅解析保留。Trigger 模型声明的是 `db_schema_version`，故该字段在真实 Agent 上恒空 |

判定规则（`SupportsNativeIdentityControl`）：`collection_control_version >= 1 && native_identity_selectors == true`。
数字/布尔若以字符串形式返回（`intValue`/`boolValue`）也接受；缺失、类型不符或版本不足一律视为不支持。

响应处理：

| Agent 响应 | Spectra 行为 |
|------------|--------------|
| 200 + JSON 对象 | 解析字段并按上表判定 |
| 200 但正文不是 JSON 对象 | 视为「未声明能力」，记 warn 后走旧载荷 |
| 404 / 405 / 501 | 明确「路由不存在/未实现」（`UnsupportedRoute`），记为不支持 |
| 其它状态（401/403/5xx 等） | 返回 `AgentResponseError`，不缓存、不降级 |
| 传输错误、超时 | 返回错误，不缓存、不降级 |
| 响应体超过 8 MiB（`agentResponseLimit`） | 按错误处理 |

缓存（`CapabilityCache`）：

- key 为规范化 Agent base URL（`agentBaseURL`：scheme + host + path，去尾斜杠；地址非法时退化为去尾斜杠的原串）。
- 进程内共享实例 `defaultCapabilityCache` 默认 **TTL 10 分钟、上限 256 条**，可由
  `ControlOptions.Capabilities` 覆盖；管理员批次与普通触发若未注入即共用同一份缓存。
- 只有**探测成功**才写入缓存（支持与明确不支持都写）；传输错误、鉴权失败与 5xx 一律不写，也绝不据此降级。
- 读取时超过 TTL 的条目立即删除并重新探测；写入时先清过期条目，再按时间淘汰最旧条目，保证条目数不超上限
  （淘汰最旧 = 最近写入时间最早，不是 LRU）。
- 失效：`POST /joblens/collection` 返回 404/405/501 **且响应体不是结构化业务错误**（路由缺失）时立即
  `Invalidate` 该 Agent 并让**本次**请求改发旧载荷；该路径不把「不支持」回写缓存，下一次请求会重新探测
  （升级后的 Agent 不必等待 TTL）。业务 `not_found`（作业尚未登记）不失效缓存，Agent 的原生能力仍成立。

### 5.2 `POST /joblens/collection` 请求

| 字段 | 类型 | 本版本取值 |
|------|------|------------|
| `selector` | object | 恒为原生身份形态（见下） |
| `scope` | `instance` \| `job` | 按身份推导（见下） |
| `ensure_registered` | bool | 恒 `true`：要求 Agent 先刷新发现再匹配 |
| `operation` | `set` \| `reset_auto` | 恒 `set`；构造器支持 `reset_auto`，但本版本没有调用方 |
| `collectors` | string[] | 节点侧实例名（注册中心别名映射后），`set` 时非空 |
| `expected_revision` | uint64 | 省略：无条件绑定，最后写入者生效 |

`selector` 两种形态只能取其一：

| 形态 | 字段 |
|------|------|
| 原生身份 | `scheduler_type`、`clusterName`、`JobNativeID` 必填；`clusterTag`、`step_id` 可选 |
| 实例句柄 | `JobID`（内部记录 ID 十进制字符串） |

Spectra 只使用原生身份形态：`buildCollectionPayloads` 只填 `selector` 的原生字段，从不发送实例句柄（JobID）
（Spectra 不持有 Agent 实例句柄，也不为 Agent 分配内部 ID）。Trigger 侧边界校验：两种形态同时出现 →
400 `invalid_request`；原生形态缺必填字段 → 400 并列出缺失项；`JobID` 配 `scope=job` → 400；
`expected_revision` 配 `scope!=instance` → 400。显式空串、布尔或对象等非字符串值被拒绝（`JobNativeID`/`step_id`
的整数形式会被无损转成字符串，其余字段的整数形式拒绝）。

原生身份归一化（`NativeJobIdentity`）：

| `scheduler_type` | 接受 | 拒绝 |
|------------------|------|------|
| `condor` | `"ClusterId.ProcId"`，两段都是十进制，原样透传 | 缺 proc、空段、三段（`1.2.3`）、带 `step_id` |
| `slurm` | 十进制逻辑作业号，可带 `.step` 后缀（`67890`、`67890.3`） | 非十进制、step 非十进制、`step_id` 与后缀冲突 |
| 其它 | - | `unsupported cluster type` |

发送时 `JobNativeID` 不带 step 后缀（Slurm 也只发逻辑作业号），step 单独放 `step_id`；
`clusterTag`/`step_id` 为空时字段省略（`omitempty`）。不拼接数字、不哈希、不转换成内部 JobID。

`scope` 语义与推导（`CollectionScopeInstance`/`CollectionScopeJob`）：

- `instance`：只改该实例的绑定。
- `job`：Agent 解析其**当前本地全部实例/step**（能力声明里的 `job_scope=current_local_instances`）；
  响应 `targets` 列出实际命中的实例，调用方不得把本次快照当成对未来 step 的订阅。
- 缺省推导：Condor → `instance`；Slurm 带 step → `instance`；Slurm 不带 step → `job`（不猜测 step 0）。
- 显式 `scope=job` 配 Condor 在构造阶段收窄为 `instance`（Condor 库存按执行实例计）。

`operation` 与 `collectors` 规则（构造阶段直接拒绝，不依赖 Agent 兜底）：

- `set`：必须给出非空 `collectors`；显式 `[]` 表示持久停止采集，Spectra 本版本没有停止入口，故拒绝。
- `reset_auto`：必须省略 `collectors`，携带即拒绝。
- 未知操作拒绝；`collectors` 中出现空名拒绝。

重试（`ControlDispatcher.do`）：只对传输错误与 5xx 重试，**501 除外**（属于显式不支持）；4xx 是确定性结果，
不重试。普通触发沿用配置的重试参数，管理员批次固定 1 次（`add` 不重试，响应不确定后重读登记而不是重发）。

### 5.3 成功响应与结构化错误

成功响应（Trigger `CollectionControlResponse`）：

```json
{
  "status": "accepted",
  "targets": [{
    "JobID": "42",
    "JobNativeID": "172.0",
    "revision": 3,
    "mode": "manual",
    "desired_collectors": ["cpumem_collector"],
    "applied_collectors": [],
    "applied_attach_token": 2,
    "draining": false,
    "errors": []
  }]
}
```

`targets` 是「被精确解析到的实例」清单，字段含义：`JobID` 为内部记录 ID 的十进制字符串（防 JS uint64 精度丢失）；
`JobNativeID` 为调度器原生字符串，Slurm 不含 step；`revision` 是已受理（accepted）的记录修订号；
`mode` 是绑定模式（`manual`/`auto`）；`desired_collectors`/`applied_collectors` 是期望/已生效采集器；
`applied_attach_token` 是实际生效的调度器附着令牌；`draining` 表示该实例的停止是否仍在排空；
`errors` 是逐实例应用错误（如 `collector_init_failed`），可以非空而整体仍是 200。响应必须满足上述模型，
否则 Trigger 回 502 `core_response_invalid`。

Spectra 的受理判据只有 `status`（`ControlResult.Accepted`：`ok`/`success`/`accepted`，忽略大小写与空白）。
普通触发把响应体原样回传（仅追加 `node_name` 便于前端定位节点）；管理员批次只使用 `status`，`targets` 不落库，
受理后才记录登记时间，随后仍以「该节点与 step 的各所需采集器是否出现新样本」作为成功判据。

结构化错误信封：Agent 侧为 `{"status":"error","code":...,"message":...,"candidates":[...]}`；Trigger 归一化后的
HTTP 错误体为 `{"code":...,"message":...}`（有候选时附 `candidates`，不带 `status`）。Trigger 兼容嵌套
`{"error":{...}}`、`error_code`、`candidate_instance_ids` 与旧 `msg`，`candidates` 只暴露实例句柄；
**无法识别的 code 一律回 503**（Core 未给 code 时兜底为 `core_error`，同样落到 503）。
code 与 HTTP 状态的对应（`_COLLECTION_ERROR_STATUS`）：

| 状态 | code |
|------|------|
| 400 | `invalid_request`、`invalid_argument`、`invalid_selector`、`invalid_collectors`、`unknown_collector` |
| 404 | `not_found`、`no_verified_instance`、`instance_not_found`、`job_not_found` |
| 409 | `ambiguous_selector`、`ambiguous`、`stale_revision`、`revision_conflict`、`generation_closing`、`closing_generation`、`snapshot_changed`、`cursor_invalidated` |
| 502 | `core_response_invalid`（Trigger 自产：Core 响应不合契约） |
| 503 | `unavailable`、`identity_unavailable`、`persistence_unavailable`、`store_unavailable`、`control_unavailable`、`service_unavailable`、`not_ready`、`rpc_unavailable`（Trigger 自产） |

Spectra 只在 `/joblens/collection` 的 404 响应体上读取 `code`，用于区分业务 `not_found` 与路由缺失
（见 §5.4）；其余非 2xx 一律按 HTTP 状态作为失败返回（`AgentResponseError`），批次项记 `unknown` 并
重读登记，不做「按错误码猜测身份」的重试。因此 409（歧义/过期修订）必须由调用方重新预检，而不是由
Spectra 自动改写选择器。

### 5.4 旧协议回退（仅限明确不支持）

只有 Agent **明确不具备**新能力时才发旧载荷：

| 判据 | 说明 |
|------|------|
| 能力路由 404/405/501 | 路由不存在或未实现 |
| 能力路由 200 但缺必需声明 | `collection_control_version < 1` 或 `native_identity_selectors != true` |
| 能力路由 200 但正文不是 JSON 对象 | 视为未声明能力 |
| `/joblens/collection` 返回 404/405/501 且响应体不是结构化业务错误 | 声明了能力但路由缺失：先失效缓存，再补发一次旧载荷 |
| `/joblens/collection` 返回 404 且 body `code` 属于 `not_found` 家族，请求 `ensure_registered=true` | 业务上「作业尚未登记」：**不失效缓存**，补发一次旧载荷；旧载荷失败则返回其错误 |
| `/joblens/collection` 返回 404 且 body `code` 属于 `not_found` 家族，请求未要求按需登记 | 业务错误原样返回，不降级 |
| `/joblens/collection` 返回 200 且 body 是 `status=error` + `not_found` 家族 | 与 404 业务 `not_found` 同等处理（按 `ensure_registered` 决定是否补发一次旧载荷） |

**绝不降级**的情形：409、503、其它 5xx、401/403、传输错误与超时（含能力探测阶段的 5xx）、
业务 `not_found` 但未要求按需登记，以及 `reset_auto` 等旧协议无法表达的操作。降级只针对单次请求，
不改写后续请求的契约选择。

旧载荷（`LegacyCollectionRequest`）：`POST /joblens/{condor|slurm}_job`，body 为
`{"opt":"add","JobID":<uint64>,"slot":...,"Lens":[节点侧实例名],"sub_attr":{...}}`：

- Condor：`slot` 必填（旧协议无法确认执行 slot 时直接报错，不做猜测）；`JobID` 为原生 ID 去点拼接的
  uint64（`"12.34"→1234`，与冻结 TAP `parseJobIDToUint64` 一致）；`sub_attr` 为
  `{"cluster_id":<uint64>,"proc_id":<uint64>}`，`owner` 有值才带。
- Slurm：`JobID` 为逻辑作业号 uint64；`sub_attr` 为 `{"job_id":<uint64>,"step_id":<uint64>}`，step 缺省 `0`，
  `user` 有值才带；`job_id` 为 0 拒绝。
- **`JobID` 只作旧 Agent 作业注册键**：身份仍由 typed `sub_attr` 提供；`JobID` 按冻结 TAP 基线取值
  （拼接/逻辑作业号），Spectra 不分配哈希，也不发实例句柄（`JobID`）。
- 旧协议只有 `opt=add`：`reset_auto` 直接报错，不会改写成 `opt=add` + 空 `Lens` 假装成功。

> 代际差异修正（2026-11-06）：本仓 Trigger 的旧路由要求 `JobID`（`SlurmJobRequest.JobID` 必填；
> `CondorJobRequest.JobID` 虽可选但 `add_condorjob`/`add_slurmjob` 在缺失时报 500 "JobID is required"）。
> 此前版本旧载荷不带 `JobID`，对现网 Agent 全部触发失败（IHEPCondor 集群因此无采集数据）；现恢复基线语义。
> 「新 Trigger + 旧 Core」组合在能力路由上得到 503 时，Spectra 仍按 §5.4 不降级、直接报错；
> 部署时仍须把 Trigger 与 Core 作为同一代升级。

### 5.5 语义边界（有意为之）

- **旧协议 remove 语义本版本不变**：Spectra 不发送 `opt=remove`，Trigger 的 `condor_job`/`slurm_job` 也只接受
  `opt=add`；「移除/停止采集」在本版本没有下发入口，不能通过空 `Lens` 伪造。设计文档中「legacy remove 变为
  停止采集」的语义变更属于后续版本，尚未落地。
- **Slurm 批次按 item 自身的 step 下发**：预检把每个已知 step 展开为独立 item（无登记信息时按 Trigger 既有的
  step `0` 约定，不推测其他 step），下发时 `dispatchItem` 传该 item 的 `StepID`；普通触发不传 step，
  由 §5.2 的 scope 推导决定（Slurm 无 step → `job`，交给 Agent 解析本地全部 step）。
- **普通触发与管理员批次共用同一构造器**：`buildCollectionPayloads` 是唯一载荷来源，区别只有重试参数和
  `collectors` 的来源（普通触发取请求采集器，批次取 Agent 已配置作业级采集器与 Spectra 支持集的交集），
  两者都先把 Spectra 采集器名映射为节点侧实例名。
- 采集控制与读取授权解耦：本地实例句柄不是授权凭证，采集命中范围不能扩大 §2 的令牌授权或 §4 的读取窗口。

## 长作业身份和观测边界

IHEP HTCondor：`cluster_name=IHEPCondor`、`job_id=9848641.0`（`<Cluster>.<Proc>` 字符串）。Condor 裸数字 ID 返回 400 且提示 Proc 格式，不要自动补 `.0`；其他不规范 ID 的校验取决于调度器/授权路径，客户端仍应提供完整原生作业号。`hepjob -slurm` 需依据实际集群注册信息选择对应 Slurm `cluster_name`，不可沿用 IHEPCondor，仓库示例 `slurm_cluster_2` 不是生产映射保证。

collect 是幂等 ensure 命令：每次调用都会下发给 Agent，由 Agent 的 durable binding 判断是否需要变更；成功即登记持续监控。仅确认**新样本**时每次检查间隔至少 10 秒、单次等待最多 5 分钟。长作业按调度器状态运行到确认终态或用户截止时间，不周期性重 POST；若 RUNNING 作业的 coverage.to 停止推进，可重发一次 collect。绑定已一致时返回 `already monitoring`，节点重启/升级丢失绑定后会重新登记；Agent 的失败/未收敛原因原样透传。下载资源须按需使用、保存在私密目录，不能将带令牌 URL 写入公开仓库或日志。
