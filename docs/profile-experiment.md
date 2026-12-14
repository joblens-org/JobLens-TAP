# Condor 画像双源实验

仅用于自己提交且正在运行的 Condor 作业。Spectra 每次开流实时查询调度器，要求唯一在运行的作业且节点记录的 clusterTag 与授权 schedd 一致；管理员可见性不能证明作业归本人。当前仅用于固定测试节点，尚未将调度器和 starter 的本次执行三元组自动绑定。重排后重新核对执行，不能用此前数据续接。

节点需启用受保护的 Trigger relay，Core 和 job_io_new.bpf.o 必须来自同一次构建。两个实例需在该作业的 applied_collectors 中、各自将 document 路由到 StreamWriter，并为 NewIO 打开 include_process_details。仅配置路由不启动采集。Spectra 需配置 JOBLENS_PROFILE_AGENT_URL、匹配的集群 scheme、节点令牌及 Condor 的 pool 和完整 schedd；确认同一身份有两个可用并发名额。

在仓库根目录运行（Python 3.9+，仅标准库）：

```sh
python3 scripts/profile_experiment.py \
  --base http://127.0.0.1:18080/joblens --cluster my-cluster --job-id 517.0 \
  --duration 35 --out /tmp/profile-517.0-run1
```

- `--base` 是 Spectra 根地址或带 `/joblens` 的入口。外部认证加 `--session-file /path/to/session`，文件只含本人 Spectra 会话值（可带 `__Host-joblens_session=` 前缀）。不要把会话值放到命令行。开发免登录环境可省略。
- `--collectors cpumem_collector new_io_usage` 是默认值。按节点配置替换为两个不同的采集器实例名。脚本发起两个独立的 v1 GET 请求，路径为 `/api/v2/joblens/profiles/stream`。它不提交作业、不启停采集器，也不重试或跨执行拼接样本。
- `--duration` 单位秒，从发起请求前开始计时，包含握手。到期断开两路连接；在此之前收到正常 `end` 可提前结束。输出目录必须是新路径，重复实验请换目录。

每个实例各写一份 `<实例名>.ndjson`，保留校验通过的完整原始行（包括数据和控制帧）。原始记录含进程信息，请私下保存。`summary.json` 与标准输出只记录实验标识、耗时、计数、观测范围和状态，不记 Cookie、服务地址、错误正文或进程明细。

退出码 0 表示两路元数据与响应头吻合，节点内部 `JobID` 和 `execution_id` 一致，每路至少一条数据，序号各自从 1 连续递增，逐帧 `observed_begin_ns <= observed_end_ns`，且正常结束或到达时限。请求里的 `job_id` 是调度器原生编号，不能与内部 `JobID` 直接比较。摘要的 `min_begin_ns`、`max_end_ns` 是各自覆盖范围的边界，来自节点单调时钟，不能当 UTC 也不能证明连续覆盖或两路严格同步。数值正确性需再按原始载荷核算。

退出码 1 时查 `errors` 和各路 `stop`：例如 `http_429_rate_limited` 表示并发配额已满，`gap` 另带原因，`unexpected_eof` 表示未见终帧就断开，`interrupted` 表示用户中止。心跳不算数据。失败目录仅供排查。参数和输出路径错误返回 2。

采集完成后执行 `python3 scripts/verify_profile_experiment.py /tmp/profile-517.0-run1`。使用自定义实例名时同样传 `--collectors CPU实例 IO实例`。该工具只复算本轮 CPU 和 NewIO 的流载荷：

- CPU 使用成员的 utime、stime、cutime、cstime 总增量除以同一对样本的系统总 tick 增量，再乘在线核数和 100。一个满核约为 100%，多进程可超过 100%。
- IO 逐成员用 rchar、wchar 字节增量除以 sample_mono_ns 的实际间隔，单位 B/s，代表已跟踪系统调用的字节数，不等于物理磁盘吞吐。无明细的成员不能补零。
- 首样和无法差分的行不计入速率对。任一方向无可复算样本、窗口不合法、汇总不一致或误差超过 max(0.01, 参考值绝对值 × 0.001) 均返回非零。复算能检查帧内计数与速率的一致性，不能单独证明采集覆盖率或原始计数正确。

离线测试：`python3 scripts/test_profile_experiment.py -v`。测试只验证客户端行为，实验数据须另用真实作业采集。
