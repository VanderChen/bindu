# 开发与扩展指南

本文面向需要给 bindu 增加新能力（新平台、新工作负载、新邻居压力、新实验类型、新报告图表）的工程师或 AI agent。协作红线、凭据保护与 TDD 流程见[协作规范](../usage/contributing.md)，测试分层与运行方法见[测试用例指南](testing.md)，需求与测试 ID 对应关系见 [TRACEBILITY.md](../../sandbox-bench/TRACEBILITY.md)。

## 1. 开发环境与代码结构

- **Go 1.22**：评测控制面、Guest Agent、压力生成器与离线报告均在 [`sandbox-bench/`](../../sandbox-bench/)，仅使用标准库与 `golang.org/x/sys` 等少量依赖。
- **Python 3.12**：[`sandbox-bench/bridge/kuasar_e2b/`](../../sandbox-bench/bridge/kuasar_e2b/) 是连接上游 E2B SDK 的长驻桥接进程；代码检查用 `ruff`，测试用 `pytest`。
- **CI 门禁**（见 [`sandbox-bench/.github/workflows/ci.yml`](../../sandbox-bench/.github/workflows/ci.yml)）：
  - `gofmt` 无差异、`go build ./...`、`go vet ./...`、`go test -race -cover ./...`；
  - Guest Agent 交叉静态编译：`CGO_ENABLED=0 go build -o /tmp/sandbox-bench-agent ./cmd/sandbox-bench`；
  - Bridge：`ruff check .` 与 `pytest` 全绿。

核心 Go 包职责一览（均位于 `sandbox-bench/` 下）：

| 包 / 目录 | 职责 | 改动时的典型扩展场景 |
|---|---|---|
| `cmd/sandbox-bench/` | CLI 子命令（`capabilities`/`validate`/`calibrate`/`run`/`analyze`/`report`/`clean`/`agent`）与 Guest Agent 入口 | 注册新 Provider、增加子命令或 agent 操作 |
| `internal/config/` | 实验 YAML 解析、默认值、严格字段校验、模板/release/校准准入 | 新增实验维度、矩阵字段或校验规则 |
| `internal/domain/` | `TaskResult`、`MetricSample`、JSONL 读写、NUMA 类型 | 扩展落盘字段（需保持向后兼容与脱敏） |
| `internal/controller/` | cell 展开、随机序、预热、M1–M4 通用编排、M5 跨沙箱编排、超时与清理 | 新增实验类型的执行流程 |
| `internal/platform/` | `SandboxPlatform` SPI、统一 Conformance 套件、Fake 与 Kuasar 适配器 | 接入新的沙箱平台 |
| `internal/guest/` | Guest Agent 协议、任务执行、邻居压力生命周期管理、指标快照 | 新增 Guest 侧操作或压力类型 |
| `internal/workload/` | 固定工作量负载（WL-MIX v1/v2）、单调时钟 TEL、阶段指标、交付物质量校验 | 新增或升级工作负载版本 |
| `internal/neighbor/` | CPU、内存、元数据 IO、数据 IO、持久化（fsync）压力器与阶段调度器 | 新增邻居压力画像或混合压力模式 |
| `internal/calibrate/` | L0–L3 压力档位探针与本地校准 | 新压力类型的基准标定 |
| `internal/collect/` | Host/Guest cgroup、PSI、`/proc` 采集器 | 新增采集指标（注意 `unavailable` 不填零） |
| `internal/analyze/` | P50/P95/P99、bootstrap 置信区间、SLO Goodput、有效密度、核数加速比、邻居劣化 | 新增统计口径 |
| `internal/report/` | 离线读取 run 产物，按实验过滤样本，生成摘要、CSV、JSON 与 SVG | 新增图表或实验报告章节 |

## 2. 扩展点一：接入新的沙箱平台（Provider）

bindu 的控制器只依赖通用 SPI，**不允许**在 `internal/controller/` 中出现平台私有分支（由契约测试 `TestControllerUsesOnlyGenericSPI` 保护）。

1. **实现 SPI**：在 `internal/platform/<your_provider>/` 新建包，实现 [`internal/platform/spi.go`](../../sandbox-bench/internal/platform/spi.go) 中的 `SandboxPlatform` 接口（共 13 个方法）：
   - 元信息与准入：`Name`、`Version`、`Capabilities`、`Validate`；
   - 生命周期：`Create`、`Probe`、`Info`、`Pause`、`ConnectResume`、`Delete`、`ForceCleanup`；
   - 执行与观测：`Execute`、`Inventory`。
2. **如实声明能力**：`PlatformCapabilities` 决定配置准入。例如平台不支持实例级 NUMA 覆盖时，`CreateTimeNUMAOverride`/`NUMALocal` 等必须为 `false`，让 `config.Validate` 明确拒绝，而不是静默降级为 `platform_default`。
3. **统一错误分类**：返回 `platform.NewError(class, op, provider, err)`，使用 `ErrTimeout`、`ErrProbeFailed`、`ErrResourceExhausted`、`ErrCapabilityUnsupported` 等标准 `ErrorClass`。
4. **注册 Provider**：在 [`cmd/sandbox-bench/main.go`](../../sandbox-bench/cmd/sandbox-bench/main.go) 的 `capabilities` 分支与 [`cmd/sandbox-bench/cli_m1.go`](../../sandbox-bench/cmd/sandbox-bench/cli_m1.go) 的 `experimentProvider` 中接入新 `type`；如平台需要路由持久化，实现独立的 `RouteStore`（参考 `kuasar.NewDiskRouteStore`）。
5. **编写契约测试**：先写基于内存 Fake/模拟传输的单元测试，再接入 [`internal/platform/conformance.go`](../../sandbox-bench/internal/platform/conformance.go) 的统一 Conformance Suite，覆盖 Create→Probe 就绪、超时、幂等 Delete、unsupported 不填零等契约。

## 3. 扩展点二：新增或升级工作负载（Workload）

当前正式负载为 `WL-MIX v2`（`cpu_serial → memory → metadata_io → data_io → persistence` 五阶段固定工作量）。

1. **定义版本与规格**：在 [`internal/workload/workload.go`](../../sandbox-bench/internal/workload/workload.go) 中新增 `Version`（如 `v3`）及对应的默认常量/构造函数分支。`Spec` 中的 `Phases`、`Deliverables`、`QualityValidator`、`Limits` 和输入参数都会参与 `InputHash` 计算。
2. **保持测量口径**：
   - 使用**固定工作量**而非时间盒：干扰增大时应表现为完成时间变长；
   - TEL 必须由 Guest 内单调时钟测量（`time.Since`），不得使用控制面 SDK 的 `exec.duration_ms` 代替；
   - 每个阶段输出带 `workload.phase_duration_ms` 和 `phase` 标签的 `MetricSample`；
   - 产出交付物摘要（SHA-256）并执行质量校验，只有校验通过才置 `quality_pass=true`。
3. **接通 Guest 分发**：如新增负载 ID 或操作，检查 `internal/guest/agent.go` 的 `run_workload` 分发逻辑，并确认 Host 侧 `internal/controller/guest_client.go` 传递的参数与超时一致。
4. **注意部署边界**：Guest Agent 二进制被烘焙进沙箱模板（`/usr/local/bin/sandbox-bench-agent`）。修改 `internal/workload` 或 `internal/guest` 后，必须重新构建静态 agent 并按[运维指南](../deploy/ks-site.md#本地-registry-与模板重建)重建模板，否则沙箱内仍运行旧代码。
5. **测试**：在 `internal/workload/` 增加确定性测试（输入哈希稳定、固定 seed、阶段指标齐全、质量失败可检出），并同步更新 `TRACEBILITY.md`。

## 4. 扩展点三：新增邻居压力画像或档位

邻居压力同时服务于 M4 `EXP-NEIGHBOR`（箱内共驻）和 M5 `EXP-XNEIGHBOR`（跨沙箱独立邻居 VM）。

1. **实现压力器**：在 [`internal/neighbor/`](../../sandbox-bench/internal/neighbor/) 参考现有实现新增 worker：
   - CPU：`cpu.go`（constant / burst / trace，支持占空比）；
   - 内存：`memory.go`（容量驻留 + 顺序/随机带宽，固定 seed 访问计划）；
   - 元数据 IO：`metadata.go`（create/stat/read/rename/delete 混合）；
   - 数据 IO：`data_io.go`（ buffered / direct，顺序/随机读写，限速）；
   - 持久化：`persistence.go`（`fdatasync`/`fsync`，可注入 `FileSystem` 便于单测）。
2. **接入 Guest 与守护进程**：在 `internal/guest/agent.go` 的 `start_neighbor` 分支中注册新 `kind`。跨沙箱实验必须依赖常驻守护进程 `agent neighbors-daemon` 持有压力 goroutine，不能依赖一次性 CLI 进程存活。
3. **阶段与混合编排**：多阶段压力使用 `PhaseScheduler`，泊松到达/突发混合压力使用 `MixedRunner`。
4. **校准**：在 `internal/calibrate/local.go` 的 `LocalProber.Probe` 中为新 `kind` 增加探针分支，通过 `sandbox-bench calibrate` 生成绑定当前 Host 的 `calibration.json`，禁止跨机器复制校准数值。
5. **测试**：使用临时目录与可注入接口编写确定性测试（参考 `io_test.go`、`memory_test.go`、`cpu_test.go`），验证取消传播、资源清理与统计计数。

## 5. 扩展点四：新增实验类型（如 EXP-XXX）

以 M5 `EXP-XNEIGHBOR` 为参考，新增一种实验类型需要按顺序改动以下位置：

1. **配置层**（`internal/config/`）：在 `types.go` 增加矩阵/实验字段，在 `parse.go` 设置默认值，在 `validate.go` 增加合法组合与能力门控校验，并补充 `mX_test.go`。
2. **编排层**（`internal/controller/`）：实现 cell 展开公式（逻辑维度点 × `independent_runs`）、角色创建顺序（邻居先就绪并确认首帧指标，再创建受害者）、TTI/TEL 计时、失败保留与逆序清理。通用逻辑放 `runner.go`，独立流程参考 `xneighbor.go`。
3. **报告层**（`internal/report/`）：定义该实验的样本过滤契约（只消费哪些角色/NUMA/有效样本）、基线选择规则和伤害/加速比公式；缺基线或缺能力时留空并说明，不插值、不填零。
4. **CLI 与文档**：更新 `run --types` 帮助文本、[`docs/usage/experiments.md`](../usage/experiments.md) 的矩阵公式与 YAML 示例、[`docs/design/architecture.md`](../design/architecture.md) 的实验模型。
5. **追踪与验收**：在 `TRACEBILITY.md` 登记新需求 ID 与测试 ID，先用 Fake 做全矩阵单测，再在真实站点跑独立 `experiment_id` 的 smoke。

## 6. 扩展点五：新增统计指标或报告图表

1. **统计计算**：在 [`internal/analyze/statistics.go`](../../sandbox-bench/internal/analyze/statistics.go) 添加纯函数（如新的分位数、置信区间或 Goodput 口径），保持固定种子可复现，P99 等样本不足时按门控不输出。
2. **报告生成**：在 [`internal/report/`](../../sandbox-bench/internal/report/) 读取 `task_results.jsonl` 与 `metric_samples.jsonl`，先过滤再绘图。核心过滤契约见[系统设计](../design/architecture.md#报告与可追溯性)。
3. **产物规范**：离线命令 `sandbox-bench report --run <dir> --output <dir>` 不得触发任何沙箱操作；正式审查后的 `summary.md`、逐任务 CSV 和 SVG 统一归档到仓库根目录的 [`reports/<YYYY-MM-DD-标签>/`](../../reports/README.md)，**不要**放回 `sandbox-bench/` 代码目录。

## 7. 提交前自检清单

```bash
cd /path/to/bindu/sandbox-bench
gofmt -l cmd internal          # 应无输出
go vet ./...
go test -count=1 -race ./...

cd bridge/kuasar_e2b
.venv/bin/ruff check .
.venv/bin/pytest -q
```

- [ ] 新行为先有失败测试，再有最小实现；未放宽既有断言。
- [ ] `TRACEBILITY.md`、相关使用/设计文档已同步。
- [ ] 未修改 11 个上游 clone 目录，未读取或提交凭据三件套。
- [ ] 报告与图表只使用有效样本，失败/超时/SLO 越线均如实披露。
