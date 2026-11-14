# JobLens 前端 HTTP API 契约（v1 冻结 + v2 变更注记）

管理员资源与作业总览新增接口见 [admin-overview.md](admin-overview.md)：前缀
`/api/v2/joblens/admin`，要求管理员会话，POST 额外校验 CSRF。

> **契约 v2 变更（2026-09-19，公网收敛）**：
> - 认证列全面收紧：前端面端点（含原公共端点 `query_clusters`/`collectors`/`job_opt`/详情流）
>   一律要求有效会话（fail-closed）；豁免面见 `auth-storage.md` 的 v2 注记。
> - 删除端点：`/api/v2/joblens/es_health`、`POST /api/v2/joblens/share`。
> - 统一 health：`GET /health` 与 `GET /api/v2/joblens/health` 同一实现，响应 `{"status":"healthy"}`
>   （不含 ES/版本信息）。
> - 就绪探针：`GET /ready` 与 `GET /api/v2/joblens/ready` 检查管理 API、registry、调度器与
>   SQLite；成功返回 `{"status":"ready"}`，失败返回 503 + `{"status":"unready"}`。
>   **失败项、地址和错误只写服务端日志**（状态变化时），响应不暴露依赖细节。
> - 访问令牌面（原 share/agent）路径与语义见 `agent-api.md`（v2）。
>
> 权威来源（v2）：`backend/cmd/joblens/main.go`、`backend/internal/vizapi/`。

> 权威来源（v1 细节）：`legacy/backend/` Python 参考实现快照。Go 重写必须保持本文的 envelope 形态、
> 业务分支码、错误形状、cookie/CSRF 语义逐字段不变；diftest 以本文为对账依据。
> 引用格式 `文件:行号` 均相对 `legacy/backend/`。

## 1. 路由总表与挂载前缀

### 查询与展示时间（v2）

前端的时间选择器、作业时间和图表时间按浏览器本地时区展示。查询参数携带明确的 ISO8601 偏移（`Z` 或 `±HH:MM`），偏移按所选日期计算，兼容夏令时；详情页内部窗口使用 epoch 毫秒，详情流请求使用 UTC `Z`。

`query_job` 的 `submit_time_start/end`、`start_time_start/end` 按实际时间点比较，区间包含端点。兼容旧的 `YYYY-MM-DD HH:mm:ss` 参数及调度器响应，裸字符串固定解释为 `Asia/Shanghai`（UTC+8），不依赖浏览器或服务器系统时区。后端返回的旧裸时间与 `MM-DD-YYYY, HH:mm:ss` 监控记录也按 UTC+8 解析后转换为浏览器本地时间；已有显式偏移须保留。

### Monitored Job 备注与归档（v2 扩展）

`GET /api/v2/joblens/user_records` 每条记录新增 `note`（字符串，默认空）和 `archived`（布尔，默认 false）。归档仅改变列表分类，不删除监控记录或指标，不授予详情权限。

`PATCH /api/v2/joblens/monitor_records/:id/note` 接受 `{ "note": "..." }`，最多 500 个字符，允许空串清空；成功返回 `{status:"200",msg,data:{note}}`。`PATCH /api/v2/joblens/monitor_records/:id/archive` 接受 `{ "archived": true|false }`，成功返回 `{status:"200",msg,data:{archived}}`。只允许当前会话的记录属主修改（管理员代查可读但不可代改），正式认证模式需有效 CSRF；记录不存在或非属主返回 404，输入非法返回 400。归档只修改本地列表分类，不查询调度器或授予作业详情权限；属主可归档或恢复自己的任意记录，包括运行中、旧记录及调度器暂时不可用的记录。

挂载关系（`app/main.py:295-321`）：auth/oidc/passwd 路由挂根路径；streaming/joblens/share/relay/agent
挂 `/api/v2`；dashboards/collectors 挂 `/api/v2/joblens`。`api/joblens.py` 路由自带 `/joblens` 段。

认证列：`cookie`=session cookie（`get_username` 依赖，`api/joblens.py:50-62`）；
`admin`=要求 is_admin；`token`=URL token 即凭证（免 cookie）；`公开`=无认证。

### 1.1 joblens 业务（api/joblens.py，前缀 /api/v2 → /api/v2/joblens/*）

| # | 方法 路径 | 认证 | 请求 | 成功响应形态 |
|---|---|---|---|---|
| 1 | GET /joblens/query_job | cookie | Q: cluster_name*,page*,limit*,target_username,user_groups,sort_by=jobSubmitTime,sort_order=desc,status,service_node,job_id,work_node,submit_time_start/end,start_time_start/end,force_refresh | 旧 `{status:"200",msg,data:{joblist,total,stats,partial?}}`（:72-156）|
| 2 | GET /joblens/query_clusters | 公开 | 无 | 新 `ok(list)`（:162-182）|
| 3 | GET /joblens/user_groups | cookie | Q: target_username,cluster_name* | 旧 `{status:"200",data:{userGroups:[{group,cluster_name}]}}`（:188-217）|
| 4 | GET /joblens/query_services | cookie | 无（服务端取 registry 配置） | 旧 `{status:"200",data}`（:223-243）。转发结果经服务端进程缓存共享（TTL 15s）；registry 故障时回退最近一次成功列表（stale-while-error，warn 日志），从未成功过才返回 500 |
| 5 | POST /joblens/job_opt | 公开 | B: `{cluster_name,jobId,user_groups[]}` | 旧 `{status,msg,data}`（collect_service 返回）（:249-277）|
| 6 | POST /joblens/monitor_record | cookie | B: `{jobInfo{jobId,...},tgt_username,cluster_name,user_groups[]}` | 旧 `{status:"200"}`（:283-320）|
| 7 | GET /joblens/is_recorded | cookie | Q: job_id*,cluster_name*,user_groups | 旧；无记录时 `status=J06`（:326-354）|
| 8 | GET /joblens/user_records | cookie | Q: tgt_username,user_groups | 旧 `{status:"200",data:records[]}`（:360-388）|
| 9 | POST /joblens/job_is_exist | cookie | B: `{jobId,target_username,cluster_name,user_groups}` | 旧；分支 `J05`/`J01`/`J07`（:394-455；J07 为 Go 侧上游故障扩展）|
| 10 | POST /joblens/job_monitor_data | cookie | B: `{jobId,target_username,start_time*,end_time,cluster_name,user_groups,sections,interval,since,cursor,limit}` | 旧（monitor_service 返回；404 软状态=未采集）（:461-522）|
| 11 | POST /joblens/job_is_monitoring | cookie | B: `{jobId,cluster_name,user_groups}` | 旧 `{status:"200",data:{is_monitoring,time_diff,first_seen,last_seen,observed_hosts}}`（:528-576）；`first_seen/last_seen` 是监控首末样本时间（Time 缺失时为 null），`observed_hosts` 为授权范围内样本最多 64 个去重主机名（无样本为空数组），不是完整的调度器执行节点列表。停止作业详情仅在历史启动时间/节点缺失时分别以 `First Monitored` / `Observed Node` 展示观测值，不冒充调度器元数据。|
| 11b | POST /joblens/jobs_are_monitoring | cookie | B: `{cluster_name*,target_username,jobs*:[{jobId*,user_groups}]}`，≤200 条 | 旧 `{status:"200",data:{statuses:{[jobId]:{is_monitoring,_error?}}}}`。joblist 页专用批量版：**不查 ES**，`is_monitoring` 取调度器授权结果（调度器命中=true；仅历史授权/不可见=false）；调度器故障/证据异常为 false+`_error=true`。**快照快速路径**：页内作业优先由与 #3 query_job 同源同键的 jobCache 快照直接判定（零逐作业探测，同时按 AuthorizeJob live 分支同语义推进 grant）；快照不可用/缺席的作业回退逐作业探测（作业间有界并行 ≤12，per-tag 走进程内 TTL 缓存，正 `JOBLENS_VISIBILITY_CACHE_TTL` 默认 90s/负 2s）。详情页的时间范围语义（time_diff/first_seen/last_seen）仍由 #11 承担。|
| 12 | GET /joblens/health | 公开 | 无 | 新 `ok(data)`；失败 err+500（:582-592）|
| 13 | GET /joblens/es_health | 公开 | 无 | 新 `ok(data)`；502 `UPSTREAM_ERROR`/500（:598-610）|
| 14 | GET /joblens/ready | 公开 | 无 | 新 `ok(null)`（:616-619）|
| 47 | GET /joblens/cluster_overview | cookie | Q: cluster_name*, target_username | 新 `ok({total,stats,by_job_type[],by_host[],by_group[],scheduler_type,default_group_dimension,group_dimensions[],partial?})`（授权范围快照统计与分布，top20；admin 未代查=全集群。`partial` 仅在来源截断/部分来源失败时输出（omitempty 向后兼容）；全部来源作业查询失败返回可重试上游错误，映射 502；成功空队列为 200/0 非失败。组维度新契约（2026-11-04）：`scheduler_type` ∈ {condor,slurm}，`default_group_dimension` 按整张授权快照选择（Condor 任一行 RealGroup 非空→`condor_real_group`，否则任一行 AcctGroup 非空→`condor_acct_group`，否则回退 `condor_real_group`，非逐行 fallback；Slurm 恒 `slurm_unix_group`）；`group_dimensions[]` 为该调度器全部维度（Condor 两维：`{id:"condor_real_group",label:"实验组",source:"HepJob_RealGroup"}` / `{id:"condor_acct_group",label:"计费组",source:"AcctGroup"}`；Slurm 三维：`{id:"slurm_unix_group",label:"Unix组",source:"group_name"}` / `{id:"slurm_account",label:"计费账户",source:"account"}` / `{id:"slurm_unix_gid",label:"Unix组ID",source:"group_id"}`），每维对象 `{id,label,source,items:[{name,count}],total,covered_count,missing_count,other_count}`：items 仅 RUNNING、count 降序/name 升序、Top20；total 为已获得范围内 RUNNING 行数；covered_count 为全桶非空行数（非 Top20 之和）；missing_count=total-covered_count；other_count=covered_count-sum(items)，即 sum(items)+other_count+missing_count=total，不承诺来源全集；GID 0 是有效桶 `"0"`；缺字段行计入 missing，不跨维度补值；空队列仍按集群类型返回维度。旧 `by_group` 含义与输出值不变（仍按 HepJob_RealGroup 直读，Slurm admin 行该字段为空不补值）|
| 48 | GET /joblens/running_jobs_live | cookie | Q: cluster_name*, target_username | 新 `ok({jobs:[{job_id,cluster_tag,owner,job_type,group,scheduler_groups,host,job_start_time,cpu_percent,mem_mb,connections,pid,cpu_sample_time,net_sample_time}]})`（RUNNING + 配对授权最新样本，≤500；族采样时间为空表示该族无样本。`job_start_time` 为调度器真实开始时间——admin 全量路径透出 Condor JobStartDate / Slurm start_time（UTC RFC3339），未开始/未上报为空串，不把提交时间冒充开始时间；超限截断按真实开始时间降序保留最新，缺开始时间回退提交时间。`scheduler_groups`（2026-11-04）为调度器组字段原值快照对象：Condor `{scheduler:"condor",condor_real_group?,condor_acct_group?}`，Slurm `{scheduler:"slurm",slurm_account?,slurm_group_name?,slurm_group_id?}`（GID 为可选非负整数、0 有效、缺失/非法缺席）；仅真实调度器来源的行携带，legacy 行键缺席；`group` 字段旧语义不变，仅供展示，不参与可见性与筛选。2026-11 R2 起新增两个可选键：`mem_request_mb`（申请内存，MiB；Condor 取 classad RequestMemory（已归一 MiB，提交侧任意单位写入前已换算），>0 才输出，缺失/0 不落键；Slurm 的 memory 为带单位字符串、归一规则未定，暂不输出）与 `mem_peak_mb`（峰值内存，MiB；= max(自作业开始时间以来 ES cpumem 样本 mem_rss_kb 最大值, 当前最新样本 mem_mb)，服务端按 (集群,tag,jobid) 以 10 分钟 TTL 缓存重算，无开始时间/无样本/峰值查询失败时缺席——峰值查询失败降级为缺席+warn 日志，端点仍 200）|
| 49 | GET /joblens/cluster_timeseries | cookie | Q: cluster_name*, collector, group_by, from*, to*, interval, top_n | 新 `ok({timestamps[],metrics})`（每作业桶内均值归约；(tag,jobid) 配对授权过滤；组合桶预算 ≤65536 超限 400）|

> 注：`query_job` 响应行新增 `_cluster_tag`（来源调度 tag，供前端复合键合并 running_jobs_live）。2026-11-04 起调度器作业行（query_job `joblist` 行，admin 全量行同构）另增 `scheduler_groups` 原值快照对象（形态同 #48 `scheduler_groups`）：Condor `{scheduler:"condor",condor_real_group?,condor_acct_group?}`（RESTD 普通/admin 投影追加 `AcctGroup`，不新增 AccountingGroup），Slurm `{scheduler:"slurm",slurm_account?,slurm_group_name?,slurm_group_id?}`；源字段原值保留（仅空白判定用 TrimSpace，不截取 AcctGroup 层级），GID 为可选非负整数（0 有效；null/缺失/负数/小数/bool/非法字符串缺席，不折叠为 0），不查本机组文件；`HepJob_RealGroup` 等 legacy 键输出值不变（普通 Slurm 历史 account→HepJob_RealGroup 兼容映射不删除，admin 旧字段不偷偷补成 account）。2026-11 R2 起 Condor 作业行（query_job `joblist`、admin 全量行、running_jobs_live 输入行）另增可选键 `mem_request_mb`（申请内存，MiB，>0 才输出；Slurm 暂缺，见 #48）。`scheduler_groups` 只供展示（维度分布/表格），不用于可见性、tag 路由、作业身份或 AdminJobFilter（旧 `hepjob_real_group` 筛选仍按 ClassAd `HepJob_RealGroup`，Slurm ClassAd 筛选仍 `not_applicable`）。样本边界：IHEP Condor 同作业可同时携带 HepJob_RealGroup 与 AcctGroup（如 physics / BES.physics.default），INK 曾有仅 AcctGroup 有值的 RUNNING 样本；生产 Slurm 620004 单样本（PENDING）实测 account=gpupwa / group_id=290 / group_name=physics，不声明全队列或运行态覆盖率。

### 1.2 流式与可用性（api/streaming.py、api/stream_availability.py，前缀 /api/v2）

| # | 方法 路径 | 认证 | 请求 | 响应 |
|---|---|---|---|---|
| 15 | GET /share/{token}/stream | token | Q: from,to(成对),collector,fields,max_records≤100000,cursor | NDJSON 流：meta/records/ping/done 帧（streaming.py:121-193）；HTTP 语义错误 404/410/400/422 |
| 16 | POST /share/{token}/stream | token | 同上（body/query 续传） | 同上（streaming.py:122 双方法同函数）|
| 17 | POST /joblens/job_monitor_data/stream | cookie | B(DetailRequest): `{jobId,cluster_name,start_time,end_time,since,sections,outputs,user_groups,target_username,max_points(2..10000),charts[]}` | NDJSON 流；422 窗口/选择错误、403 不可见、401 无会话（streaming.py:196-321）|
| 18 | GET /share/{token}/availability | token | 无 | `{exists,count,job_id,cluster_name}`；404/410/403/429/502（stream_availability.py:17-68）|

### 1.3 分享 / AgentToken / 静态文档（api/share.py，前缀 /api/v2）

| # | 方法 路径 | 认证 | 请求 | 响应 |
|---|---|---|---|---|
| 19 | GET /docs/data-intro | 公开 | If-None-Match | 新形态 JSON+ETag 304（share.py:43-46）|
| 20 | GET /docs/data-intro/version | 公开 | 同上 | `{document,version}`+ETag（share.py:49-60）|
| 21 | POST /joblens/share | cookie | B: `{cluster_name*,job_id*,user_groups[]}` | 新 `ok(result)`；400/500 err（share.py:66-111）|
| 22 | GET /joblens/agent-token | cookie | 无 | 新 `ok(row|null)`+no-store（share.py:117-126）|
| 23 | POST /joblens/agent-token | cookie | 无（groups 取 session 快照） | 新 `ok(row)`（share.py:129-149）|
| 24 | DELETE /joblens/agent-token | cookie | 无 | 新 `ok(null)`（share.py:152-159）|

### 1.4 数据中转与 Agent（api/relay.py、api/agent.py，前缀 /api/v2，token 即凭证）

| # | 方法 路径 | 认证 | 请求 | 响应 |
|---|---|---|---|---|
| 25 | GET /share/{token} | token | Q: from,to(成对) | 标准 HTTP 语义（非 envelope）：200 `{job,introduction_url,generated_at,data}`；404/410/400/502 平铺 `{error:...}`（relay.py:45-104）|
| 26 | POST /agent/{token}/collect | token | B: `{cluster_name*,job_id*}` | 200 `{status:"accepted",message,recorded,note}`；404/410/400/429/502（agent.py:117-172）|
| 27 | POST /agent/{token}/share | token | B: 同上 | 200 `{url,stream_url,availability_url,protocol_version,expires_at}`（agent.py:175-211）|
| 28 | GET /agent/{token}/guide | token | 无 | text/plain 指南（回显 token）+no-store（agent.py:214-231）|

### 1.5 仪表盘与采集器（api/dashboards.py、api/collectors.py，前缀 /api/v2/joblens）

| # | 方法 路径 | 认证 | 请求 | 响应 |
|---|---|---|---|---|
| 29 | GET /dashboards/{uid} | 公开 | 路径参数 uid | 旧 `{status:"200"/"404",data:row}`（dashboards.py:26-32）|
| 30 | PUT /dashboards/{uid} | admin | B: `{title,config(JSON 字符串，含 tabs 或 panels 数组)}` | 旧 200/403/400（dashboards.py:35-53）|
| 31 | DELETE /dashboards/{uid} | admin | 无 | 旧 200/403/404（dashboards.py:56-64）|
| 32 | GET /dashboards | admin | 无 | 旧 `{status:"200",data:rows}`（dashboards.py:67-73）|
| 33 | GET /collectors | 公开 | 无 | 旧 `{status:"200",data:{collectors:[{id,trigger,metric,section,outputs[{key,name,unit,chart}]}]}}`（collectors.py:17-45）|

### 1.6 认证端点（auth/routes.py、auth/oidc.py、auth/passwd.py，挂根路径，无 /api 前缀）

| # | 方法 路径 | 认证 | 请求 | 响应 |
|---|---|---|---|---|
| 34 | GET /auth/mode | 公开 | 无 | `{auth_mode}`（disabled 对前端显示为 dev，routes.py:57-59,156-158）|
| 35 | GET /auth/me | 公开（按模式） | 无 | `{username,permissions,groups,identity,is_admin}`；401 无会话（routes.py:161-173）|
| 36 | GET /auth/csrf | cookie | 无 | `{csrf_token}`+Set-Cookie；401/501（routes.py:176-189）|
| 37 | POST /auth/logout | 公开 | 无 | `{status:"logged_out"}`+清双 cookie（routes.py:192-200）|
| 38 | GET /auth/external/start | 公开 | Q: next(同源相对路径) | 302 → 外部 IdP（state+redirect 参数）（routes.py:203-220）|
| 39 | GET /auth/external/callback | 公开 | Q: ticket,state | 302 → 前端 next；Set-Cookie session+csrf；400/401（routes.py:223-249）|
| 40 | GET /auth/oidc/login | 公开 | Q: next | 302 → IdP authorization_endpoint（PKCE S256）（oidc.py:138-164）|
| 41 | GET /auth/oidc/callback | 公开 | Q: code,state | 302 → next_path；Set-Cookie；400/401（oidc.py:167-187）|
| 42 | POST /auth/passwd/login | 公开 | B: `{username,password}` | `{status:"ok",user}`+Set-Cookie；401/403/429/501（passwd.py:425-450）|
| 43 | POST /auth/admin/access-codes | admin+CSRF | B: `{label,permissions[],linked_username,ttl_hours}` | `{code,label,note}`（明文仅返回一次）；400/403/409（passwd.py:453-476）|
| 44 | GET /auth/admin/access-codes | admin | 无 | `{codes[]}`（passwd.py:479-482）|
| 45 | POST /auth/admin/access-codes/{code_id}/revoke | admin+CSRF | 路径参数 | `{status:"revoked"}`；404（passwd.py:485-490）|
| 46 | PUT /auth/admin/password | admin+CSRF | B: `{current_password,new_password(≥10)}` | `{status:"changed"}`+撤销当前 session；401（passwd.py:493-500）|

### 1.7 端点计数对账

- 路由条目合计 **46**（`@router.*` 装饰器全量 grep 核对；#15/#16 为同函数双方法）。
- 唯一路径合计 **45**（`/share/{token}/stream` GET/POST 同路径）。
- 按认证面：cookie 面 39 条、token 面 7 条（share stream×2、availability、relay、agent×3）。
- 与「44 端点」口径差 1~2 条，候选差异源（**未验证**该口径的精确定义）：
  a) share/{token}/stream 双方法计 1 端点；b) `/joblens/ready` 为后加探针（joblens.py:613 注释「新增」）；
  c) `/docs/data-intro*` 2 个纯静态端点是否计入。

## 2. envelope 三形态（api/envelope.py:15-26）

1. **ok(data, meta)** → HTTP 200，体 `{data, meta:{}}`（meta 可带 pagination 等）。
2. **biz(data, code, meta)** → HTTP 200，体 `{data, meta:{code, ...}}`；code 为业务分支字符串。
3. **err(code, message)** → 配合 HTTP 4xx/5xx，体 `{error:{code, message}}`。
   已用错误码：`INTERNAL_ERROR`(500)、`UPSTREAM_ERROR`(502)、`INVALID_REQUEST`(400)
   （joblens.py:182,590,606,610；share.py:76,84,91,106）。

**⚠ 现状（契约事实，diftest 必须覆盖）**：
- `biz()` 在生产代码**无调用点**（仅 envelope.py:7 docstring 与测试引用）；业务分支目前仍走旧
  `{status: PluginStatus.X, msg, data}` 形态（HTTP 200），见 #7 `J06`、#9 `J05/J01`。
- 旧形态与 ok 的混用是当前真实契约：#2/#12/#13/#14/#21-24 用新形态，#1/#3-11/#29-33 用旧形态。
- FastAPI `HTTPException` 的错误体是 `{"detail": "..."}`（如 401 `No valid session`，joblens.py:61），
  **不是** err 形态；Go 版须逐端点保持。
- relay/agent 端点用平铺 `{error: "..."}`（relay.py:55,58,61,91）——第三种错误形状，同样受冻。

**旧 `{status,msg,data}` ↔ 新形态转换规则（前端 adapter 依据）**：
- `status ∈ {"200","S00",PluginStatus.SUCCESS}` → `ok(data)`；msg 丢弃（或映射 meta.message，未验证）。
- `status` 为其他业务码（J05/J06/…） → `biz(data, code=status)`。
- `status ∈ {"400","403","404","500"}` → `err(code, msg)` + 对应 HTTP 状态码；data 丢弃。
- `status ∈ {"502","503","504"}` 保留原状态码，不折叠为 `500`；前端据此显示“服务暂不可用”的全局提示与重试入口。
- 反向（diftest 比对时）：新 `meta.code` ⇔ 旧 `status`；新 `error.message` ⇔ 旧 `msg`。

## 3. 业务分支码表（PluginStatus 全量，api/status.py:7-43）

| 码 | 枚举名 | 触发条件（HTTP 面） |
|---|---|---|
| 200 | SUCCESS / OK | 各旧形态端点成功 |
| 500 | INTERNAL_ERROR | 各端点兜底异常（如 is_recorded，joblens.py:351）|
| J01 | JOB_NOT_EXIST | #9 job_is_exist：调度器无此作业且无记录（joblens.py:439）|
| J02 | JOB_ADD_ERROR | #5 job_opt：TAP 采集触发失败（collect_service.py:73）|
| J05 | STOP_BUT_RECORDED | #9：作业已停止但 SQLite 有记录，data=记录（joblens.py:434）|
| J06 | NO_RECORD_FOR_JOB | #7 is_recorded：无监控记录（joblens.py:344）|
| J07 | SCHEDULER_UNAVAILABLE | #9 job_is_exist：调度器查询失败，无法确认作业是否存在（可重试）；**不得**与 J01 混用。空 tag/畸形证据仍为 500 |
| "404" | （字符串软状态） | #1 集群不可用/隐藏（joblens.py:149）；#10 数据未采集（monitor_service.py:105）；#3 组查询 ValueError（joblens.py:214）|
| "403" | （字符串软状态） | #10 作业不可见（joblens.py:497）；dashboards 403（dashboards.py:38）|
| "400" | （字符串软状态） | #8 无用户名（joblens.py:369）；#9 缺 cluster_name（joblens.py:411）；#10 缺 start_time（joblens.py:488）|
| F02-F11 | DIR_CREATE_ERROR…PATH_EXIST | **legacy HTTP 面无触发点**（仅枚举定义，grep 无生产引用；未验证其他入口）|
| J03/J04 | JOB_TYPE_INVALID / WORKNODE_JOBLENS_ERROR | 同上，无 HTTP 触发点 |

## 4. 认证与中间件契约

- **Session cookie**：名 `__Host-joblens_session`；CSRF cookie 名 `__Host-joblens_csrf`
  （auth/state.py:22-23）。属性：HttpOnly、Secure（`JOBLENS_AUTH_COOKIE_SECURE` 默认 true）、
  SameSite=Lax、Path=/、Max-Age=会话 TTL（默认 28800s）（auth/routes.py:62-71；config/__init__.py:88-95）。
- **CSRF**：需要 CSRF 的会话态写端点（admin 操作、Agent Token 管理、监控记录 Note/Archive）强制校验；请求头 `x-csrf-token`。
  `GET /auth/csrf` 每次调用**轮换** token（UPDATE，auth/state.py:318-338），前端每次获取后立即更新内存值；
  写请求遇到精确的 `403 {"detail":"CSRF validation failed"}` 时共享一次刷新并最多重试一次，普通 403 不刷新。
  校验使用恒时比较（compare_digest，auth/state.py:355）。登录前无 session，用 Origin 头防跨站
  （passwd.py:399-407）。
- **401 契约**：业务端点在 external_ticket/legacy_compat 模式下无有效 session →
  `HTTPException 401 {"detail":"No valid session"}`（api/joblens.py:60-62；streaming.py:203-204）。
  后端**不做** 302 到登录页；前端收到 401 后自行跳 `/auth/external/start?next=...`（302 由
  routes.py:203-220 发往 IdP）。`next` 只允许同源相对路径（禁 `//`、`/\` 开头，routes.py:84-94）。
- **CORS**：`CORS_ALLOWED_ORIGINS` 逗号分隔白名单；含 `*` 直接拒绝启动（带凭证请求必须显式
  Origin，app/main.py:298-301）；`allow_credentials=True`、methods/headers=`*`（main.py:302-308）。
- **日志脱敏**（RequestLoggingMiddleware，app/main.py:149-248）：
  - `x-request-id`：透传请求头，缺失则生成 uuid4 hex；响应头回附（main.py:165,198）。
  - query 敏感键值替换 `[REDACTED]`：authorization/cookie/csrf/jwt/password/secret/session/ticket/token
    （SENSITIVE_LOG_KEYS，main.py:54-64）；超 256 字节截断（main.py:74-79）。
  - token 路径脱敏：`/api/v2/share/`、`/api/v2/agent/` 前缀后首段替换 `***`（main.py:130-146），
    仅影响日志不改路由。
  - 响应体摘要：≤64KB 的 JSON 提取 `status`/`msg|detail` 记入 app_status/app_msg（main.py:89-103）。
  - 日志事件：`request_started` / `request_finished`（≥400 或 app_status 异常升 warning）/ `request_failed`。

## 5. Go 移植注意（非契约，提示）

- 双方法路由（#15/#16）、双前缀拼装（router 自带 `/joblens` + include `/api/v2`）需在路由注册层显式对齐。
- 三种错误形状并存（err 形态 / 旧 status 软状态 / HTTPException detail / relay 平铺 error），不可统一。
- `monitor_record` 幂等（重复记录返回不同 msg 但同 status 200，joblens.py:303-313）；`job_opt` 幂等。
