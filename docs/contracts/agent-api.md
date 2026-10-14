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

说明：管理面（#1-#3）成功响应用 envelope `ok()` = `{"data":..., "meta":{}}`，错误用
`err()`；令牌面（#4-#12）用标准 HTTP 语义裸 JSON。

**单一来源约定（内容收敛）**：同一事实只在一处定义，其余位置引用或渲染，避免文档漂移——
- 字段别名与 ES 路径：部署采集器注册表（`internal/model/registry.go`），经 `/guide` 的
  「Registered metric aliases」段渲染；
- Agent 端点清单：路由注册（`internal/vizapi/agent.go`）与 `/skill` 手册；
- 发布基线（`ver-*@<hash>`）：`internal/version`（`version.Baseline`），于渲染 `guide`/`skill`/
  `data-intro` 时注入。

`/data-intro` 曾内嵌 `endpoints`/`fields` 副本（与上述来源漂移），现予以删除。

## 2. Token 模型（统一访问令牌）

- 唯一主动凭证 = 用户级**访问令牌**（物理表 `agent_tokens`，名字保留以兼容 Python 基线，
  Phase 5 再统一命名）。
- **有效性** = 存在 + 未 `revoked` + `expires_at` > 当前 UTC ISO8601（字典序比较）。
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

## 长作业身份和观测边界

IHEP HTCondor：`cluster_name=IHEPCondor`、`job_id=9848641.0`（`<Cluster>.<Proc>` 字符串）。Condor 裸数字 ID 返回 400 且提示 Proc 格式，不要自动补 `.0`；其他不规范 ID 的校验取决于调度器/授权路径，客户端仍应提供完整原生作业号。`hepjob -slurm` 需依据实际集群注册信息选择对应 Slurm `cluster_name`，不可沿用 IHEPCondor，仓库示例 `slurm_cluster_2` 不是生产映射保证。

成功 collect 登记持续监控；仅确认**新样本**时每次检查间隔至少 10 秒、单次等待最多 5 分钟。长作业按调度器状态运行到确认终态或用户截止时间，不周期性重 POST。预检发现 new_io_usage 已就绪时可能返回 `already monitoring`；best-effort 幂等不承诺每次重复请求都有此结果。下载资源须按需使用、保存在私密目录，不能将带令牌 URL 写入公开仓库或日志。
