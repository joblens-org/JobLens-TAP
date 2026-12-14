# 用 MCP 追问自有 Condor 作业

Spectra 提供标准 Streamable HTTP MCP 服务。使用任意支持 Bearer 的 MCP 客户端均可直接连接；本目录的客户端用固定规则做可复现实验，供模型自主选择工具时作为对照。

## 连接门户

1. 登录 Spectra，在作业列表打开 **Agent API**，复制已有的 **Agent Token**。如尚未创建，在同一窗口创建。令牌的轮换与撤销继续使用这里的 Rotate 和 Revoke；轮换后请更新所有使用旧令牌的客户端。
2. 目标须是本人正在运行的 Condor 作业。连接 `https://<站点>[/joblens]/api/v2/joblens/mcp`，使用 `Authorization: Bearer <Agent Token>`。下方脚本从权限为 `0600` 的文件读取单行令牌值，文件内不加 `Bearer` 前缀。
3. Spectra 根据 Condor 的 `RemoteHost` 在现有 registry 中定位唯一健康的节点实例。本地集成可用 `JOBLENS_PROFILE_AGENT_URL` 覆盖节点地址。节点 Core 与 Trigger 需支持受保护的按需采集和本次执行身份核验；可用预设以实际查询为准。

## 五个工具

| 工具 | 输入 | 结果与使用约定 |
|---|---|---|
| attach_job | cluster、job_id | 核对作业归属，返回绑定本次执行的 attach_id。 |
| get_job_metrics | attach_id、seconds（1–86400） | 仅查询本次启动后授权时间窗的 ES 聚合，CPU %、RSS 字节、读写 B/s；分别列样本数。 |
| list_profile_capabilities | attach_id | 返回节点真正启用且网关支持的 presets、时长和记录上限。仅代表可请求，不代表目标存在或已挂载。 |
| capture_profile | attach_id、operation_id、preset、duration_ms，可选 background | 默认等待终态。新观测用新键（1–64 个英文字母、数字、短横线或下划线）；同键同参数取回原结果，不会重启。后台返回 accepted 或 running，均不保证已有样本。 |
| stop_profile | attach_id、operation_id | 只停止当前绑定下的指定操作，等到 end 及 released=true；已结束时返回原终态。 |

可选预设为 point-getrusage、span-wall、file-io、on-cpu、off-cpu，以实际发现为准。每个作业一次一个预设，100–60000 ms；单次最多 64 条记录。遇到 result_limit 保留 partial 并换新操作号缩短时窗。off-CPU 仅统计已完成的等待；热点跳过调度器切换帧。工具不回传完整调用栈或进程明细。不要把连续两个窗口当作同时采样。

断开 MCP HTTP 请求不等于停止后台采集。需要提前结束时，使用相同的操作编号调用 `stop_profile`。

## 运行客户端

这是**规则驱动**的 Python 客户端演示，不调用模型。需要 Python 3.11+ 和官方 MCP Python SDK（验证版本 `mcp==1.30.0`，包含 HTTPX 依赖）。在独立环境安装：

```sh
python -m pip install 'mcp==1.30.0'
```

在 Spectra 根目录运行。只使用 HTTPS；入口可带 `/joblens`，自签环境可加 `--ca-file /private/ca.pem`。

```sh
python scripts/profile_agent.py --base https://spectra.example.org/joblens \
  --cluster my-cluster --job-id 526.0 --token-file /private/agent-token \
  --out /tmp/profile-run-1 --test-stop
```

- 先查最近 300 秒的历史指标，再依次采集可用的 on-CPU、off-CPU。每个短窗默认 1600 ms，可用 `--duration-ms` 设为 100–60000 ms。
- 读写速率有样本且均值为正，或 CPU 栈出现 I/O 相关内核叶帧时，优先追问 `file-io`。否则，若有执行样本或已完成阻塞，追问 `span-wall`。每次最多追加一个可用预设。证据或预设不足时不追加。历史服务不可用不妨碍在线采集。
- 可选 `--test-stop` 另启一个 60 秒后台窗口，收到 accepted 或 running 回执后等待约 1.25 秒，按同一操作编号提前停止，检查终态和资源释放。它不参与诊断。
- `--out` 必须是新目录。读取 `report.md` 的中文判断和 `report.json` 的指标、热点、质量及分支理由。只有有样本的数值零才是实测零；历史无样本、服务不可用、未覆盖及无正值均不能说明作业没有活动。不同窗口的样本数和累计阻塞时长不可相除。

报告不写入 Agent Token、绑定或操作编号。

离线验证：`python -B scripts/test_profile_agent.py -v`。测试通过官方客户端访问模拟 HTTP 服务，不需要在线作业。
