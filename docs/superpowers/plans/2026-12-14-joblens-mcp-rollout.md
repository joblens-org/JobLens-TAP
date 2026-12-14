# JobLens MCP 第一版上线步骤

2026-12-14 · 配套节点变更：[JobLens #14](https://github.com/joblens-org/JobLens/pull/14)。本文是发布操作说明，不代表已经部署。

**复用现有 Agent Token、集群 scheme、注册中心和 ES。** 登录用户从作业列表的「Agent API」复制 MCP 地址和已有 Token。客户端以 Streamable HTTP + Bearer 接入；不需要另行签发作业凭据、维护用户名单或新增站点开关。常规 CPU、内存和 IO 继续查 ES，在线采集只在请求的短窗口运行。

## 发布顺序

1. **节点先行。** 用通过门禁的统一 RPM 更新有维护窗口的 Condor 执行节点。安装前留旧 RPM、配置和停写的 LevelDB 备份；Core 与配套 BPF 对象一起更新。保留原持久采集选择和 ES 输出。按 [节点契约](https://github.com/joblens-org/JobLens/blob/feature/profile-relay-e2e-test-20261211/doc/point-capture-pilot.md) 启用已有的 Core/Trigger `point_capture` 和实际适用的预设；MCP 无需开启 v1 订阅。目标程序没有对应符号时不要配置实验程序的函数名。
2. **核对现有服务发现。** Condor `RemoteHost` 的主机部分应在 `/services/by-host/{host}` 对应唯一健康的 Trigger；scheme 中节点令牌、逻辑集群名、完整 schedd、pool 和 ES 索引应与现场一致。由后端确认可达。找不到唯一实例就报不可用，不猜端口，不跨节点重试。仅固定节点联调才需要 `JOBLENS_PROFILE_AGENT_URL`。
3. **发布 Spectra。** 同一提交构建后端、前端 nginx 镜像，记录新旧 digest；按现有站点流水线先后端后前端。第一版使用单后端，执行绑定留在进程内 10 分钟，重启后需重新 attach。检查正式域名 `/joblens/api/v2/joblens/mcp` 能传递 Authorization、Accept 和返回的 JSON，长请求未被外层代理截断。
4. **验证后开始实验。** 用本人运行中的完整原生号执行 [示例客户端](../../../scripts/profile_agent.md)，先读 ES、列预设，再做约 1.6 秒短窗观测；单独验证一次提前停止。核对非属主拒绝、旧 Token 被撤销或轮换后失效、同号重排后旧绑定失效、持久选择和常规 ES 样本正常。用正式登录验证复制的 URL 不含令牌。未提供可用预设的节点不得误判为零命中。

## 实验和回退

- 对 3–4 个真实应用按需选预设，记录窗口、质量和依据。事件达到 64 条上限时缩短观测，不把部分覆盖当全量；不同窗口不相除。保留 ES 基线、规则客户端和真实模型调用的区别。
- 发现错归属、不能释放或原有监控受影响时立即暂停新实验。用相同绑定和操作编号停止在途采集，核对节点释放；必要时退回上一对 Spectra 镜像。节点独立故障再在空闲窗口回退原统一 RPM 和配置，复验常规采集。令牌撤销或轮换复用门户原入口，会影响使用同一令牌的其他客户端。
