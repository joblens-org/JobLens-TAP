# JobLensSpectra

JobLens 统一仓库：前端（Vue 3 + Vite）+ 后端（Go 单体，自 JobLens-TAP 合并演进）。

## 仓库结构

```
├── backend/                     # Go 后端（monorepo 后端根）
│   ├── cmd/ internal/ pkg/      # TAP 数据面 + viz 基础层（单体 cmd/joblens 规划中）
│   ├── tests/                   # Go 集成测试 + fixtures（detail_v1 35MB / detail_v2_golden 26 case）
│   ├── tools/                   # difftest（双跑对拍）与 POC 用例
│   ├── doc/                     # TAP API 文档（对外契约）
│   ├── deployments/             # TAP 服务镜像（Dockerfile）
│   └── scripts/                 # 部署触发、POC 脚本
├── legacy/backend/              # Python 后端快照（difftest 对拍基线与移植参考，Phase 5 退役）
├── frontend/                    # 前端（Vue 3 + Vite + Vitest）
├── nginx/                       # 前端容器 nginx 配置
├── docs/contracts/              # 合并冻结契约（stream-v2 / http-api / agent-api / tap-data-plane / auth-storage）
├── docs/superpowers/plans/      # 合并与重写计划（Go 重写路线图与分阶段执行计划）
├── docs/performance/            # POC 与性能结论文档（go-merge-poc / poc-pit-index-filter）
└── docker-compose.yml           # dev 整栈编排（过渡期后端为 Python 镜像）
```

## 构建与运行

```bash
# 后端（Go 1.25+；Go 代码与测试均在 backend/ 下执行）
cd backend && go test ./...

# Python 参考实现（difftest 基线；在 legacy/ 下运行以保持 `import backend.*`）
cd legacy && python -m pytest backend/tests -q

# 前端
cd frontend && npm ci && npm run test:unit && npm run build

# 容器编排（后端过渡期仍为 Python 镜像）
docker compose build && docker compose up -d
```

## CI（GitLab）

`.gitlab-ci.yml` 三条测试线 + 两个镜像 + 部署触发：

- `test-go`：`backend/` 下 `go vet ./... && go test ./...`
- `test-python`：`legacy/` 下 pytest（保持对拍基线绿）
- `test-frontend`：`npm ci && npm run test:unit && npm run build`
- `build-backend-image`：`legacy/backend/Dockerfile` → `dockerhub.ihep.ac.cn/joblens-management/joblens-visualisation-backend`
- `build-frontend-image`：`frontend/Dockerfile` → `.../joblens-visualisation-frontend`
- `trigger-deploy-pipeline`：main 分支触发部署项目（需配置 `TARGET_REGISTRY_USER/PASSWORD`、`GITLAB_URL/GITLAB_PROJECT_ID/GITLAB_TOKEN`）

## 合并与重写进度

- **Phase 0 完成**：Python 后端并入 `legacy/backend/`、契约冻结（`docs/contracts/`）、fixtures 与 v2 golden、`backend/cmd/difftest` 双跑对拍工具、两仓 CI 准备
- **Phase 1 完成**：viz 基础层 Go 化——config / cluster / collectors / store / scheduler / auth（与 legacy 逐条对齐，`go test -race` 全绿）
- **仓库结构收敛**：Go 后端（cmd/internal/pkg/tests/tools/doc/deployments/scripts）迁入 `backend/` 子目录；`legacy/` 保留根位至 Phase 5 退役；CI / compose / Dockerfile / 脚本路径同步更新
- **Phase 2 完成**：detail 管线 Go 化——golden 26/26 逐帧回放通过、真实数据跨实现对拍 6 用例通过（`docs/performance/phase2-realdiff.md`）
- **Phase 3 完成**：业务端点（前端面 46 + Agent 面 + auth 13 路由）与路径合并落地、`cmd/joblens` 单进程可运行；本地 `go test -race -short ./...` 22 包全绿。真机验收（difftest 双跑 / Playwright / 性能对照）因 ES 不可达**阻塞**（见状态记录）
- 后续：Phase 4 生产灰度与回滚（计划已产出 `phase4.md`，需先过 Gate 0）→ Phase 5 legacy 退役

工作状态记录（已完成/未完成清单）：`docs/status/2026-09-18-go-merge-status.md`。
计划详情：`docs/superpowers/plans/2026-09-18-joblens-go-merge.md`（总体 v3.2）与 `phase1/2/3/4`（分阶段）；POC 结论：`docs/performance/go-merge-poc.md`。

## 来源

- 后端历史：本仓库继承自 JobLens-TAP（Go 代码现位于 `backend/`；`legacy/` 为 Python 快照）
- 前端：自 `joblens_front/frontend` 移植（含 nginx 与 compose 编排）；来源提交见首次移植提交信息
