# bindu

bindu 是基于 **Kuasar Sandbox** 的 Agent 沙箱资源消费模式评测系统：用固定工作量负载（WL-MIX v2）和可复现的实验矩阵，测量 **vCPU 规格、同机活动密度、箱内共驻压力、跨沙箱邻居争抢、绑核隔离与 NUMA 布局** 对沙箱任务时延（TEL/TTI/AE2EL）的影响，并输出可追溯的统计报告与资源归因图表。

- **评测系统本体**：[`sandbox-bench/`](sandbox-bench/)（Go 1.22 控制面 + Guest Agent + Python E2B Bridge）
- **站点与实验配置**：[`deploy/ks-site/`](deploy/ks-site/)（部署运维、实验 YAML、L1–L3 校准）
- **正式报告归档**：[`reports/`](reports/)（根目录独立报告库，按批次存放 `summary.md`、CSV 与 SVG）
- **顶层需求规格**：[Agent沙箱资源消费模式评测系统_TDD开发规格说明书.md](Agent沙箱资源消费模式评测系统_TDD开发规格说明书.md)

## 1. 核心组件与功能

bindu 采用控制面与平台解耦的分层架构：Go 控制器只调用通用 `SandboxPlatform` SPI，Kuasar 特有逻辑收敛在适配器与长驻 Bridge 中，不直接操作 Cloud Hypervisor 或 `sandbox-ctl` 私有接口。

```mermaid
flowchart LR
    subgraph Host["宿主机：评测控制面"]
        CLI["sandbox-bench CLI<br/>validate / run / analyze / report"]
        CR["controller / runner<br/>矩阵展开、预热、编排、清理"]
        PA["kuasar platform adapter<br/>SandboxPlatform SPI"]
        BR["kuasar-e2b bridge<br/>Python 长驻进程（UDS JSON-RPC）"]
        RPT["analyze / report<br/>离线统计、CSV 与 SVG"]
        CLI --> CR --> PA
        PA -->|"0600 UDS /tmp/sandbox-bench-e2b.sock"| BR
        CR --> RPT
    end
    subgraph Site["Docker 容器：ks-site"]
        API["E2B API :3000"]
        NC["node-conductor<br/>runner / builder pools"]
        VM["沙箱实例与 VMM"]
        GA["Guest Agent<br/>WL-MIX v2 + 邻居守护进程"]
        API --> NC --> VM --> GA
    end
    BR -->|"上游 e2b==2.25.1 SDK → 127.0.0.1:23000"| API
    GA -->|"单调时钟 TEL、阶段指标、交付物摘要"| CR
```

| 组件 | 位置 | 核心功能 |
|---|---|---|
| **CLI 入口** | `sandbox-bench/cmd/sandbox-bench/` | 提供 `capabilities`、`validate`、`calibrate`、`run`、`analyze`、`report`、`clean` 和 Guest 侧 `agent` 子命令。 |
| **配置与准入** | `sandbox-bench/internal/config/` | 严格解析实验 YAML、展开默认值，校验模板精确绑定、平台 release/SDK、NUMA/存储能力与校准文件。 |
| **实验编排器** | `sandbox-bench/internal/controller/` | 展开实验矩阵与随机序，执行实验级/任务级预热，管理受害者与邻居生命周期、超时、失败保留和逆序清理。 |
| **平台 SPI 与适配器** | `sandbox-bench/internal/platform/` | 定义 13 方法 `SandboxPlatform` 接口与统一 Conformance 契约；提供内存 `fake` 和 `kuasar` 适配器。 |
| **E2B 桥接进程** | `sandbox-bench/bridge/kuasar_e2b/` | 长驻 Python 进程，通过 UDS JSON-RPC 2.0（`v1alpha1`）桥接未修改的上游 E2B SDK；按 Domain 池化客户端、粘滞路由、幂等建箱、脱敏错误。 |
| **Guest Agent 与负载** | `sandbox-bench/internal/guest/`、`internal/workload/` | 在沙箱内用单调时钟执行 WL-MIX v2 五阶段固定工作量，计算 TEL 与阶段耗时，校验交付物质量。 |
| **邻居压力与校准** | `sandbox-bench/internal/neighbor/`、`internal/calibrate/` | 提供 CPU、内存容量/带宽、元数据 IO、数据 IO、持久化（fsync）压力器及常驻守护进程；支持 L0–L3 档位校准。 |
| **统计与报告引擎** | `sandbox-bench/internal/analyze/`、`internal/report/` | 纯离线读取 run 产物，计算 P50/P95、bootstrap 置信区间、SLO Goodput、有效密度与邻居伤害百分比，生成 CSV/JSON/SVG。 |
| **站点部署与归因脚本** | `deploy/ks-site/` | `ks-site` 部署恢复、实验 YAML、绑核观察器（`m7_pin_watcher.py`）与 M8 宿主机无侵入归因采样器（`m8_resource_sampler.py`）。 |

> **上游目录边界**：仓库根目录下的 `accelerator/`、`cloud-hypervisor/`、`connector/`、`erofs-utils/`、`go-erofs/`、`guest-runtime/`、`kuasar-sandbox/`、`linux/`、`orchestrator/`、`rocksdb/`、`sandboxer/` 是 11 个独立的 `kuasar-sandbox/*` 上游 clone（另有 `.github/`），已被顶层 `.gitignore` 排除，**不属于本仓库交付，必须保持零改动**。详见[系统设计](docs/design/architecture.md)。

## 2. 如何使用

### 2.1 环境前置条件

1. **工具链**：Go 1.22+、Python 3.12（或兼容的 Python 3）、Docker、`curl`。
2. **站点与 Bridge**：按 [ks-site 部署运维指南](docs/deploy/ks-site.md)启动 `ks-site` 容器、本地 registry（`127.0.0.1:5000`）、`sb-bench-{1c1024m,1c2048m,2c2048m,4c2048m}` 模板和 kuasar-e2b bridge（UDS `/tmp/sandbox-bench-e2b.sock`）。
3. **本地凭据**：配置 `deploy/ks-site/credentials.env`、`deploy/ks-site/e2b_api_key`、`deploy/ks-site/bridge.json`（只需存在且可读，**不要打印或提交内容**）。

### 2.2 最小真实链路冒烟

以下命令使用 [`deploy/ks-site/exp-core-smoke-m4.yaml`](deploy/ks-site/exp-core-smoke-m4.yaml)（3 个 vCPU 点 × 1 轮 × 每格 2 任务）验证真实链路，**不产生正式性能结论**：

```bash
export BINDU_ROOT="$PWD"
test -S /tmp/sandbox-bench-e2b.sock
test -r "$BINDU_ROOT/deploy/ks-site/credentials.env"
test -r "$BINDU_ROOT/deploy/ks-site/e2b_api_key"
test -r "$BINDU_ROOT/deploy/ks-site/bridge.json"

# 站点 YAML 含原验证机绝对路径，用临时副本替换为当前仓库路径，不改入库配置。
python3 - <<'PY'
import os
from pathlib import Path
root = Path(os.environ["BINDU_ROOT"])
source = root / "deploy/ks-site/exp-core-smoke-m4.yaml"
target = Path("/tmp/exp-core-smoke-m4.yaml")
target.write_text(source.read_text().replace("/home/qi/projects/bindu", str(root)))
PY

cd "$BINDU_ROOT/sandbox-bench"
go build -o /tmp/sandbox-bench ./cmd/sandbox-bench

# 新冒烟前清理适配器路由/幂等缓存；run 目录使用新名字，保留历史结果。
rm -rf .sandbox-bench
/tmp/sandbox-bench validate --experiment /tmp/exp-core-smoke-m4.yaml
RUN_DIR="runs/exp-core-smoke-m4-$(date +%Y%m%d-%H%M%S)"
/tmp/sandbox-bench run \
  --experiment /tmp/exp-core-smoke-m4.yaml \
  --types EXP-CORE \
  --run-dir "$RUN_DIR"
/tmp/sandbox-bench report --run "$RUN_DIR" --output "$RUN_DIR/report"
```

成功时 `run` 返回码为 0，并输出 `run_dir=... tasks=6 ...`。若返回码为 1，部分结果仍会保存，**不要删除失败现场**。

### 2.3 常用 CLI 速查

| 命令 | 用途 |
|---|---|
| `sandbox-bench capabilities --provider kuasar_sandbox` | 只读查询平台能力与版本 |
| `sandbox-bench validate --experiment <yaml>` | 校验配置、矩阵、模板与校准准入，不创建沙箱 |
| `sandbox-bench calibrate --experiment <yaml> --output <json>` | 在真实 Provider 上标定 L1–L3 压力档位（需维护窗口） |
| `sandbox-bench run --experiment <yaml> --types EXP-CORE,EXP-DENSITY --run-dir <dir>` | 执行实验矩阵；`--types` 支持 `EXP-CORE`、`EXP-DENSITY`、`EXP-NEIGHBOR`、`EXP-XNEIGHBOR` |
| `sandbox-bench analyze --run <dir>` | 离线统计 `task_results.jsonl`，写 `analysis.json` |
| `sandbox-bench report --run <dir> --output <dir>` | 离线生成摘要、CSV/JSON 与 SVG；省略 `--output` 时写 `<run>/report` |
| `sandbox-bench clean --run <dir>` | 清理 run 下本地临时目录，保留原始结果 |

正式 M4/M5 配置、全字段说明、重试—合并方法论见[实验使用指南](docs/usage/experiments.md)。

## 3. 开发与扩展

开发前请阅读 [开发与扩展指南](docs/development/extending.md) 和 [协作规范](docs/usage/contributing.md)。核心扩展点：

- **接入新平台**：实现 `internal/platform/spi.go` 的 `SandboxPlatform` 接口，如实声明 `Capabilities`，接入 CLI Provider 分支并跑通统一 Conformance Suite。
- **新增/升级工作负载**：在 `internal/workload/` 定义新版本与固定工作量阶段，保持 Guest 单调时钟 TEL 与质量校验；改动后需重建 Guest 模板。
- **新增邻居压力画像**：在 `internal/neighbor/` 实现压力器，接入 `guest/agent.go` 与常驻守护进程，并在 `internal/calibrate/` 增加校准探针。
- **新增实验类型**：按 `config`（矩阵与校验）→ `controller`（cell 展开与编排）→ `report`（过滤与基线）→ `TRACEBILITY.md` 顺序扩展。
- **新增统计与图表**：在 `internal/analyze/` 与 `internal/report/` 添加纯函数统计和过滤绘图，缺数据不插值、不填零。

所有行为变更遵循 **TDD**：先在 `sandbox-bench/TRACEBILITY.md` 登记需求与测试 ID，先写失败测试，再写最小实现。

## 4. 测试用例

普通单元/契约测试不需要 root、KVM 或真实站点。测试分层、各模块 173 个 Go 测试函数说明、fixtures 与 E2E 运行方式详见 [测试用例指南](docs/development/testing.md)。

```bash
# Go 单元/契约测试（不触发真实沙箱）
cd sandbox-bench
go test -count=1 ./...
go test -count=1 -race -cover ./...

# Python Bridge 契约测试与静态检查
cd bridge/kuasar_e2b
python3 -m venv /tmp/sandbox-bench-bridge-venv
/tmp/sandbox-bench-bridge-venv/bin/pip install -r requirements.txt
PYTHONPATH=src /tmp/sandbox-bench-bridge-venv/bin/python -m pytest tests
```

真实环境 E2E 位于 `sandbox-bench/tests/e2e/`（带 `//go:build e2e` 标签），通过 `tests/e2e/run.sh` 运行，需先备好真实站点与实验 YAML。

## 5. 实验现状与报告归档

### 5.1 核心结论速览

正式负载为 WL-MIX v2（`cpu_serial → memory → metadata_io → data_io → persistence`），SLO 90 s，成功率门禁 `success_rate_min: 0.99`。最新完整报告见 [`reports/2026-12-11-v4.1/summary.md`](reports/2026-12-11-v4.1/summary.md)：

| 实验 | 定位 | 正式任务 / 成功率 | 核心结论 |
|---|---|---|---|
| **M4 EXP-CORE** | 单沙箱核数柔性 | 150/150（1.000） | 1/2/4 vCPU 的 TEL 中位数几乎相同（65–66 s），瓶颈不在单核算力 |
| **M4 EXP-DENSITY** | 同机对称密度争抢 | 350/350（1.000） | D=1/2/4 时 TEL 中位 65.2 s → 78.8 s → 109.5 s（+68%），`D_SLO=2` |
| **M4 EXP-NEIGHBOR** | 单沙箱资源柔性（箱内共驻） | 380/380（1.000） | 箱内注入超额 CPU/内存/IO 压力，受害者 TEL 波动 <1 s；**不可外推跨沙箱** |
| **M5/M6 EXP-XNEIGHBOR** | 跨沙箱非对称邻居争抢 | M5 v2 150/150；M6 稳态 48/51 有效 | v2 因一次性 CLI 退出导致邻居未保活（已勘误）；修复保活后 CPU 2 邻居 P50 +111.8%、fsync 5 邻居 +42.4% |
| **M7/M7b EXP-XNEIGHBOR（绑核）** | SMT 感知绑核隔离 | 81/81 有效 | 受害者独占物理核 0/1 后，CPU 2 邻居伤害从 +111.8% 降至 **+30.4%**（SLO 6/6）；内存带宽与 fsync 仍需独立限流 |
| **M8 阶段与资源归因** | 分阶段 PMU / PSI / 缺页归因 | 随 v4.1 归档 | 量化 CPU、内存带宽、IO 与系统开销在各阶段的占比 |
| **EXP-NUMA** | local/remote/spread | — | 当前验证机为单 NUMA，按规格保留硬件缺口，不伪造数据或图 |

> 历史报告 [`2026-12-09-v2`](reports/2026-12-09-v2/summary.md) 与 [`2026-12-11-v2`](reports/2026-12-11-v2/summary.md) 保留原始数字与偏差记录；阅读 M5 早期结论时请以 v3 及之后的勘误为准。

### 5.2 报告与产物目录约定

| 目录 | 是否入库 | 用途 |
|---|---|---|
| **`reports/<YYYY-MM-DD-标签>/`** | **是** | **所有审查后的正式报告统一放在仓库根目录 `reports/`**：`summary.md`、逐任务 CSV、SVG/JSON 与偏差说明；保持轻量、只读、不覆盖历史批次。 |
| `sandbox-bench/runs/<run>/` | 否（gitignored） | 原始 `task_results.jsonl`、`metric_samples.jsonl`、manifest、resolved config 与离线报告，是审计与再分析的事实源。 |
| `sandbox-bench/.sandbox-bench/` | 否（gitignored） | 本地适配器路由与幂等缓存，新 run 前按规程清理。 |

归档规范与全部批次索引见 [reports/README.md](reports/README.md)。

## 6. 仓库结构与文档索引

```text
bindu/
├── README.md                         # 项目入口：组件、使用、扩展、测试与报告索引
├── Agent沙箱资源消费模式评测系统_TDD开发规格说明书.md
├── reports/                          # 独立报告库（所有入库正式报告按批次归档于此）
├── docs/
│   ├── design/architecture.md        # 组件链路、测量口径、有效性与矩阵模型
│   ├── usage/
│   │   ├── experiments.md            # YAML 全字段、CLI、正式实验与重试合并
│   │   └── contributing.md           # 多人/多 agent 协作、TDD 与安全红线
│   ├── development/
│   │   ├── extending.md              # 开发与扩展指南（平台/负载/压力/实验/图表）
│   │   └── testing.md                # 测试用例指南（UT/CT/E2E/fixtures/追踪）
│   └── deploy/ks-site.md             # 站点部署、模板重建、重启恢复与探针
├── sandbox-bench/                    # 评测系统本体（Go 1.22 + Python Bridge）
│   ├── cmd/sandbox-bench/            # CLI 与 Guest Agent 入口
│   ├── internal/                     # config/controller/platform/workload/report 等
│   ├── bridge/kuasar_e2b/            # Python E2B SDK Bridge（含 PROTOCOL.md）
│   ├── tests/                        # E2E 测试与 fixtures
│   └── TRACEBILITY.md                # 需求 ID → 测试 ID → 实现模块
└── deploy/ks-site/                   # ks-site 配置、实验 YAML、校准与归因脚本
```

- [系统设计](docs/design/architecture.md)：调用链、TEL/TTI/AE2EL 口径、有效性与实验矩阵。
- [实验使用指南](docs/usage/experiments.md)：YAML 字段、CLI 契约、正式实验与重试合并。
- [开发与扩展指南](docs/development/extending.md)：五大扩展点实现步骤与自检清单。
- [测试用例指南](docs/development/testing.md)：测试分层、模块用例、fixtures 与 E2E。
- [协作规范](docs/usage/contributing.md)：TDD、凭据保护、上游零改动与失败现场保护。
- [ks-site 部署运维](docs/deploy/ks-site.md)：容器、Bridge、模板重建与固定恢复流程。
- [Bridge 协议](sandbox-bench/bridge/kuasar_e2b/PROTOCOL.md)：UDS JSON-RPC、路由、幂等与超时。

## 7. 安全红线

凭据三件套 `deploy/ks-site/credentials.env`、`deploy/ks-site/e2b_api_key`、`deploy/ks-site/bridge.json` **需本地配置、永不入库**。文档、日志、manifest、报告和提交信息中均不得出现密钥值；Bridge socket 权限为 `0600`，所有外部调用必须有超时，实验结束后必须清理沙箱。
