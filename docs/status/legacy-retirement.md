# Python 后端退役与历史基线

## 范围与门禁

本次仅切换 visualization dev（192.168.82.26），不发布生产环境，不修改 management/RESTD 栈。
前后端新镜像统一使用 `go-<short-sha>` / `go-dev` / `go-<ref>` 标签，不覆盖旧 `:dev` 或 `:main`。
先通过现有 GitLab CI 发布 Go 单体并验收，再删除 `legacy/backend/`。
当前记录为退役准备；未取得运行验收证据前，不视为退役完成。

## 固定的恢复基线

- Spectra 源码：`ffdea90b7e2073ca71b4d04565f6d8f8dcd8a235`。
- 部署仓源码：`b4859ee`（完整提交以部署仓 Git 对象为准）。
- 已运行的 Python 镜像：`dockerhub.ihep.ac.cn/joblens-management/joblens-visualisation-backend:ffdea90b`。
- 已核实的后端 digest：`sha256:2bdb596e8e17dff9bcf50db2f4af0e7c8179a5832e3d95f00863deb5fc8915d2`。
- 配套前端：`dockerhub.ihep.ac.cn/joblens-management/joblens-visualisation-frontend:ffdea90b`。

恢复历史源码时使用独立目录，不能覆盖当前工作区：

```bash
git worktree add --detach /tmp/joblens-python-reference ffdea90b7e2073ca71b4d04565f6d8f8dcd8a235
```

历史 Python 位于该目录的 `legacy/backend/`，包含 requirements、回放和 golden 生成脚本。
在恢复目录的 `legacy/` 下使用独立虚拟环境运行；不得让历史服务对现用 SQLite 写入。
源码恢复不等于服务回滚：服务回滚需经部署仓 CI，停掉 Go 写入方后再启动 Python，不能双写。
不得直接覆盖现用数据库为旧备份；切换后的新写入需先核对并保留。

## 对拍归档策略

`backend/tools/difftest/cases.json` 保留为 v1 历史契约用例，CLI 和覆盖测试保留。
9 月 19 日认证、分享及 TAP 接口已按 v2 有意分叉，不能将 v1 对拍用于现行发布验收，
也不能通过放宽断言让旧用例适配新接口。需要复现历史对拍时恢复上述完整旧版本。

以下独立回归资产继续保留，不随 legacy 删除：

- `backend/tests/fixtures/`：detail 输入与逐帧 golden。
- `backend/internal/store/testdata/python-seeded.db`：旧库兼容夹具。
- Go 的 detail、store、auth、vizapi 和装配测试。
- `backend/deployments/ihep-condor.py`、`ihep-slurm.py`：非 legacy 的可选采集触发脚本。

Go 镜像仍保留 Python3 以支持部署配置指定的采集脚本；本次不是去除所有 Python 运行时。
源码中指向 `legacy/backend/` 的移植溯源注释及历史文档均指向上述固定提交，不是运行依赖。

## 验收记录

切换前 Python 基线已通过真实浏览器验证：

- `GET /joblens/auth/mode`：200，`auth_mode=dev`。
- 已有历史作业 `14373.0`，集群 `inkcm.ihep.ac.cn`，身份 `dev-user`。
- 时间窗口：`2026-09-11T23:30:00+08:00` 至 `2026-09-12T00:30:00+08:00`。
- `job_monitor_data`：CPU、内存、网络、IO、IO latency、FS metadata 各 595 个时间点；
  首点 `2026-09-11T23:40:27+0800`，末点 `2026-09-12T00:29:57+0800`。
- 真实详情页手动设置上述窗口后，Resources 四图正常生成 canvas，且无 `No data`。
- Go 短测试与 vet 通过；前端 245 项单测、类型检查、生产构建通过。
- 本机 Docker 不可用（I/O error）；通过 DEV 机 Compose 只读解析本地配置成功。

Go 接管结果：

- 后端镜像 digest：`sha256:6804b3af4ec1fa165d9fd381ff2481d6f0617b0b4e77c0395c8279c0635b79d0`；
  前端 digest：`sha256:447e131fc6df21c80a0f0adf15e4e0a598de3889927befe3482c3278dc62b662`。
- DEV 数据库备份：`/data/visualization-data/backups/20260920T003919Z/joblens.db`，切换前后完整性检查均为 `ok`。
- Go 容器命令 `./joblens`，监听 8000，运行中且 restart count 为 0。
- `/auth/mode`、`/auth/me`、`/api/v2/joblens/health`、访问令牌读取均返回 200。
- 权威调度器确认 `chenjing7/15693.0` 后生成可信 ownership grant；首次 `monitor_record`
  返回成功，第二次返回幂等命中，库中记录数为 1。
- 详情流返回 `application/x-ndjson`，done 帧 `complete=true`、`truncated=false`，返回 437 条记录。
- 新浏览器标签页设置真实时间窗后 Resources 四张图均生成 canvas、无 `No data`，控制台 0 error。

visualization dev 已接管；生产与 management/RESTD 栈未变。主线 Python 源码完成退役。

发布过程记录：Spectra `5780a96` 的测试与镜像构建完成，部署仓验证阶段因测试继承外部
`TEST_HOST/TEST_IP` 拒绝正常用例而失败，未切换 backend。部署仓 `82f0fdd` 显式初始化
测试变量后，CI runner 仍未采用 PATH 中的临时可执行替身；部署仓 `dc8ddd3` 改由
`BASH_ENV` 注入函数替身，并在本地与 DEV runner Shell 上验证生效。真实主机守卫未放宽，
后续按负责人意见撤销部署仓额外切换逻辑，恢复原部署仓净行为；DEV 通过 SSH 本地 override 切换固定 digest。
