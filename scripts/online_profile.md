# 自有 Condor 作业在线画像

用 Python 3 标准库，经 Spectra 为**本人提交并正在运行**的作业逐个开启短时采集。要求具备 `joblens:user` 权限的真实登录会话。节点上必须已启用相应预设，负载本身需执行被观测的操作。脚本不接收节点令牌，也不设置探针目标。

## 试点配置

仅在固定的 Condor 测试节点上启用。Spectra 配置 `JOBLENS_PROFILE_CAPTURE_CLUSTER` 为允许限时观测的逻辑集群名（空值默认关闭），`JOBLENS_PROFILE_AGENT_URL` 指向该节点受保护的 Trigger，配置对应的集群 scheme、节点令牌、pool 和完整 schedd。需要有效登录和 CSRF；不能用 dev 或管理员代查启动别人的探针。每次 POST 都会创建新请求，不要自动重试。

Core 和 Trigger 均需启用 `point_capture.enabled`，节点按 `point_capture.presets` 预设配置目标函数、文件操作及采样频率。函数探针的模块和符号必须与目标作业实际加载的 ELF 一致。只使用限时观测时不要求 StreamWriter，也不需要把这些采集器加入自动采集清单。一次作业只允许一个活动 capture，节点每次最多保存 64 条记录。高频事件应缩短观测时间或在节点配置采样比例。

此路径实时核对运行状态、属主和 schedd。当前未自动核对调度器与 starter 的尝试三元组，也没有跨节点路由；试点需独立确认目标和本次执行，重排后重新核对。

## 运行

在 Spectra 仓库根目录运行：

```sh
python3 scripts/online_profile.py \
  --base https://spectra.example.org/joblens --cluster my-cluster --job-id 517.0 \
  --session-file /private/spectra-session --out /tmp/online-517-run1 \
  --preset point-getrusage --preset span-wall:4000 --preset file-io:500 \
  --preset on-cpu --preset off-cpu
```

- 会话文件只含一行本人 Spectra 会话值，可带 `__Host-joblens_session=` 前缀。限本人可读。脚本先从相同入口 GET `/auth/csrf`，再用会话和返回的 CSRF 值 POST `/api/v2/joblens/profiles/capture`。不跟随重定向或重试 POST。
- 只需一项时只传一次 `--preset`。每项默认 3000 ms；`--duration-ms` 改全局默认，`--preset 名称:毫秒` 单独覆盖，范围 100–60000 ms。各项依次执行，每次创建独立采集 ID，**不是同一时窗**。
- 使用新输出目录。每轮的 `NN-预设名.ndjson` 保存已接收且身份、序号和格式检查通过的原始行，失败时可能不完整。仅当火焰图记录有效且终态通过时才生成 `.folded`，按相同栈合并权重；on-cpu 单位是采样次数，off-cpu 单位是已完成阻塞的纳秒数。原始记录和栈可能含进程或路径信息，留在私有目录。
- `summary.json` 和标准输出列出各轮编号、状态、采集器实测值和质量。point 是 getrusage 命中数；span 是保留的已完成区间；file-io 是采样操作数和传输字节，不代表全量吞吐。时间边界是节点单调时钟，不能按 UTC 解读。摘要不记录会话、CSRF、请求地址或错误正文。

| 退出码 | 解释 |
| --- | --- |
| 0 | `complete`：所有采集均有有效实测值，正常到期，覆盖完整、尾部读完、资源已释放且无质量告警。 |
| 3 | `partial`：至少一次采集有有效实测值但存在覆盖损失、未闭合区间、提前停止或其它质量问题。后续预设继续执行。例如 64 条日志上限可能触发 `result_limit`。 |
| 1 | `failed`：认证、请求、协议、身份或时窗校验失败，未收到终帧、未释放，或没有有效观测。停止后续预设；不把已写入的片段当作完整结果。 |
| 2 | 参数、会话文件或输出目录无效。 |

客户端核对响应头、meta、记录与 end 的采集 ID、同一内部 JobID 和 execution_id，按采集 ID 独立从 1 计序号，以终态 last_seq 为准。心跳不计入记录。实验前可运行 `python3 -B scripts/test_online_profile.py -v` 检查客户端契约；离线测试不是实机证据。

## 订阅已在采的专用实例

对已加入作业实际采集清单、且 `document` 已直连 StreamWriter 的实例，可独立使用只读 GET（需启用 Trigger 的 `profile_stream.enabled`）。一次指定一个或两个实例，例如：

```sh
python3 scripts/profile_experiment.py --base https://spectra.example.org/joblens \
  --cluster my-cluster --job-id 517.0 --session-file /private/spectra-session \
  --collectors oncpu_flamegraph offcpu_flamegraph --duration 15 --out /tmp/stacks-517
python3 scripts/verify_online_stream.py /tmp/stacks-517
```

此操作只订阅，不启动探针。根据实际实例名替换 `--collectors`。校验结果的 `ok` 表示有有效业务数据，仍应检查 `quality_complete` 和 `quality_issues`。文件 IO 的首尾不完整窗口会单列 `samples_outside_summaries`，不要把这些样本直接与完整窗口的计数做除法。
