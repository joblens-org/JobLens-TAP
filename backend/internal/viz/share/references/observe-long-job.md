# 长作业观测模板

适用场景：用户明确授权触发正在运行的作业采集。只读历史分析不得调用 collect。

1. 先核实集群映射和完整作业 ID。IHEP HTCondor：`cluster_name=IHEPCondor`、`job_id=<Cluster>.<Proc>`，例如 `9848641.0`。`hepjob -slurm` 应先向集群注册表或作业清单核实 Slurm 集群名；不要把它当作 IHEPCondor，也不要给 Condor 裸号擅自补 `.0`。
2. 从私密目录保存本资源、`scripts/joblens_watch.sh`、`scripts/joblens_analyze.py` 及 guide 内的 `joblens_fetch.py`。按 guide 检查令牌、健康状态和 data-intro/version。使用环境变量 `JOBLENS_BASE_URL`、`JOBLENS_TOKEN`，不要将包含令牌的 URL 写入命令、日志或公开文件。
3. 仅在调度器确认 RUNNING 后 POST collect 一次。collect 是幂等 ensure：重复调用会下发到 Agent，绑定已一致时返回 `already monitoring`，节点重启/升级丢失绑定后会重新登记。若 RUNNING 作业的 coverage.to 停止推进，可重发一次 collect；无须周期性轮询。对新样本的等待检查每次至少间隔 10 秒，最长 5 分钟；此期限不是作业观测或后台采集时长上限。使用窄窗口确认对应采集器的 coverage.to 推进且 stream 完整读到新样本，不能只看 exists/count。
4. 用调度器低频轮询作业状态，结束后结合 Condor history 或 Slurm sacct 确认终态。调度器不可达、作业消失或尚无 history/accounting 记录不能当成功结束。等待尾部样本落地后查询 coverage；完成、重排队、节点迁移、采集重启应分别记录。一次 collect 不保证覆盖后续所有执行实例。
5. 按 coverage 中**各采集器**的 from/to 取窗口，用 `joblens_fetch.py --mode stream --collector <id>` 分开拉取 `cpumem`、`new_io_usage`、`fs_metadata`、`net`（GPU 按需追加）。先以一小时为窗口；fs_metadata 等宽记录超时/超字节预算时缩小窗口。相邻闭区间边界仅消除完整载荷相同的重复记录；同一身份不同载荷保留冲突。缺采集器或截断报告缺口，不能宣称全量。
6. 分析本地记录时可用 `joblens_analyze.py`。按 host、collector、UTC 时间分组，跨窗口的文件须按时间先后传入分析助手；大记录先按采集器和短窗口分别分析，避免把全部记录同时装入内存。summary/job_total 与进程/文件明细不能重复加；累计计数和直方图按样本差分并识别重置。查询完整、连续采样、生命周期完整是三种不同保证。

watcher 把采集前时间包络保存为 `baseline-coverage.json`，并在运行期间通过 coverage 推进和完整 raw fetch 验证新样本，在 `new-sample-status.json` 写入 confirmed=true/false。未确认不代表停止采集；确认到新样本也不证明它由这次 collect 引起。终态后仍以 `coverage.json`、`windows.tsv`、各采集器的拉取结果和调度器终态共同检查覆盖缺口。

使用示例（脚本依赖 Bash、curl、Python 3.11+、`jq` 和调度器 CLI）：

```bash
export JOBLENS_BASE_URL='https://<JobLens 地址>' JOBLENS_TOKEN='<本地私密凭证>'
bash joblens_watch.sh IHEPCondor 9848641.0 condor ./private-observation
python3 joblens_analyze.py ./private-observation/*-new_io_usage.json
```

`squeue`/`condor_q` 查询应低频且有限退避，观测总截止时间可通过 `JOBLENS_MAX_WAIT_SECONDS` 设置（默认为持续跟随），`JOBLENS_POLL_SECONDS` 默认 60 秒。`JOBLENS_TAIL_WAIT_SECONDS` 默认 30 秒，仅等待尾部落盘，不能证明覆盖完整。输出目录请保持私密，停止脚本不会停止节点采集。

## 结果呈现交叉检查

同一时间窗内，写调用增量 `Δdata.job_total.syscw` 与 stdout 行数相近时，可提出“频繁日志输出贡献写调用”的**候选解释**。一次 write 不等于一行，且 syscw 也可能包含其他文件、管道和 socket；结合 stdout 路径、`Δwchar`、调用大小与延迟桶验证，不能仅凭 `4.82M` 次与 `4.79M` 行接近就断言 I/O 延迟根因。报告证据、窗口、单位和缺失项。
