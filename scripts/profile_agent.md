# 用 MCP 追问自有 Condor 作业

Spectra 提供标准 Streamable HTTP MCP 服务。使用任意支持 Bearer 的 MCP 客户端均可直接连接；本目录的客户端用固定规则做可复现实验，供模型自主选择工具时作为对照。

## 试点前提

1. Core 与 Trigger 使用带 `captures/presets`、`include_attempt` 的同版候选，开启受保护的 point_capture 及需要的预设。Condor 自动发现的 `cluster_name` 必须和 Spectra 逻辑集群名一致。Trigger 需要能读取当前 starter 及其工作目录中由 condor 或 root 持有的 .job.ad；无法证明本次尝试时拒绝签发，不走旧接口。
2. Spectra 单实例配置 `JOBLENS_PROFILE_CAPTURE_CLUSTER` 和固定的 `JOBLENS_PROFILE_AGENT_URL`，提供该集群的节点令牌、完整 schedd、pool、实时调度器与 ES 配置。使用真实会话模式和本仓库更新后的 nginx 规则。容器站点可用 /joblens 前缀，独立 nginx 使用站点根路径。未开启试点的集群不能签发。
3. 使用标准 HTTP MCP 客户端，地址为 `https://<站点>[/joblens]/api/v2/joblens/mcp`，请求头为 `Authorization: Bearer <本次短授权>`。只交付下文独立签发得到的授权，不共享会话、节点令牌或旧版 Agent token。启用后服务端每次工具调用都会核对当前属主、完整 schedd、GlobalJobId、NumJobStarts、JobCurrentStartDate、RemoteHost 及本地执行。只有同一份授权可以复用附件。

## 五个工具

| 工具 | 输入 | 结果与使用约定 |
|---|---|---|
| attach_job | cluster、job_id | 返回本次执行的 attach_id 和授权截止；重复调用不续期。 |
| get_job_metrics | attach_id、seconds（1–86400） | 仅查询本次启动后授权时间窗的 ES 聚合，CPU %、RSS 字节、读写 B/s；分别列样本数。 |
| list_profile_capabilities | attach_id | 返回节点真正启用且网关支持的 presets、时长和记录上限。仅代表可请求，不代表目标存在或已挂载。 |
| capture_profile | attach_id、operation_id、preset、duration_ms，可选 background | 默认等待终态。新观测用新键（1–64 个英文字母、数字、短横线或下划线）；同键同参数取回原结果，不会重启。后台返回 running 表示已取得跟读回执，不保证有样本；用原参数及 background=false 等终态。 |
| stop_profile | attach_id、operation_id | 仅停止本授权、本次启动，等到 end 及 released=true；已结束时返回原终态。 |

可选预设为 point-getrusage、span-wall、file-io、on-cpu、off-cpu，以实际发现为准。每个作业一次一个预设，100–60000 ms；单次最多 64 条记录。遇到 result_limit 保留 partial 并换新操作号缩短时窗。off-CPU 仅统计已完成的等待；热点跳过调度器切换帧。工具不回传完整调用栈或进程明细。不要把连续两个窗口当作同时采样。

授权由登录用户带 CSRF 调用 `POST /api/v2/joblens/mcp-grants`，正文仅需 cluster 和 job_id；同路径 GET 列出自己的授权，带 CSRF 的 `DELETE /api/v2/joblens/mcp-grants/{id}` 撤销。单实例内存中只保留令牌摘要，固定 10 分钟，重启即失效；每份最多 64 个操作。授权撤销/过期会取消跟读并请求节点停采，网络故障时仍受节点原时限约束。单独断开 MCP HTTP 请求不等于停止后台采集。

## 运行客户端

这是**规则驱动**的 Python 客户端演示，不调用模型。需要 Python 3.11+ 和官方 MCP Python SDK（验证版本 `mcp==1.30.0`，包含 HTTPX 依赖）。在独立环境安装：

```sh
python -m pip install 'mcp==1.30.0'
```

在 Spectra 根目录运行。只使用 HTTPS；入口可带 `/joblens`，自签环境可加 `--ca-file /private/ca.pem`。会话文件只含一行 Spectra 登录会话值，可带 `__Host-joblens_session=` 前缀。账号需要 `joblens:user`，目标须是本人正在运行的 Condor 作业。

```sh
python scripts/profile_agent.py --base https://spectra.example.org/joblens \
  --cluster my-cluster --job-id 526.0 --session-file /private/session \
  --duration-ms 1600 --out /tmp/profile-run-1 --test-stop
```

脚本通过会话获取 CSRF，再申请绑定本次作业执行的临时授权。官方 SDK 单独用 Bearer 连接 `/api/v2/joblens/mcp`，完成初始化、工具发现、作业绑定和调用。正常结束或工具报错后均使用原会话撤销临时授权。程序被强制终止或网络中断时，撤销可能无法确认。

- 先查最近 300 秒的历史指标，再依次采集可用的 on-CPU、off-CPU。每个短窗默认 3000 ms，可设 100–60000 ms。
- 读写速率有样本且均值为正，或 CPU 栈出现 I/O 相关内核叶帧时，优先追问 `file-io`。否则，若有执行样本或已完成阻塞，追问 `span-wall`。每次最多追加一个可用预设。证据或预设不足时不追加。历史服务不可用不妨碍在线采集。
- 可选 `--test-stop` 另启一个 60 秒后台窗口，收到运行回执后等待约 1.25 秒，按同一操作编号提前停止，检查终态和资源释放。它不参与诊断。
- `--out` 必须是新目录。读取 `report.md` 的中文判断和 `report.json` 的指标、热点、质量及分支理由。只有有样本的数值零才是实测零；历史无样本、服务不可用、未覆盖及无正值均不能说明作业没有活动。不同窗口的样本数和累计阻塞时长不可相除。

**独立签发给外部 MCP 客户端**：用 `--issue-grant` 代替 `--out`，只签发并以权限 0600 新建单行令牌文件。由外部客户端从私有文件读取令牌，连接同一 HTTPS MCP 路径并设置 Bearer 认证。不要把登录会话交给外部客户端。

```sh
python scripts/profile_agent.py --base https://spectra.example.org/joblens \
  --cluster my-cluster --job-id 526.0 --session-file /private/session \
  --issue-grant /private/profile.grant

python scripts/profile_agent.py --base https://spectra.example.org/joblens \
  --cluster my-cluster --job-id 526.0 --grant-file /private/profile.grant \
  --out /tmp/profile-run-2
```

`--grant-file` 直接使用已有授权，不另行签发或自动撤销。独立授权由签发者管理，到期、撤销或作业执行变更后需重新签发。报告不写入会话、CSRF、授权令牌、绑定或操作编号。

离线验证：`python -B scripts/test_profile_agent.py -v`。测试通过官方客户端访问模拟 HTTP 服务，不需要在线作业。
