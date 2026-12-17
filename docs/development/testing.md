# 测试用例指南

bindu 的测试分为四层：**Go 单元/契约测试（UT/CT）**、**Python Bridge 契约测试**、**真实环境端到端测试（E2E）** 和 **需求追踪表**。日常开发与 CI 只需要前两层，**不需要 root、KVM 或真实 Kuasar 站点**。

## 1. 测试分层与运行前提

| 层级 | 位置 | 数量 | 运行前提 | 是否接触真实平台 |
|---|---|---:|---|---|
| Go 单元/契约测试 | `sandbox-bench/cmd/`、`sandbox-bench/internal/` | 168 个 `Test*` | Go 1.22；纯内存 Fake、纯函数或固定 fixtures | 否 |
| Python Bridge 契约测试 | `sandbox-bench/bridge/kuasar_e2b/tests/` | 8 个用例 | Python 3.12 + `requirements.txt`（`pytest`、`ruff`） | 否（使用内存/模拟 E2B 服务） |
| 真实环境 E2E | `sandbox-bench/tests/e2e/` | 5 个 `TestE2E*` | 构建标签 `-tags=e2e`；运行中的 `ks-site`、模板、Bridge 与 `SANDBOX_BENCH_E2E_EXPERIMENT` | 是（除 `density-fake` 外） |
| 需求追踪 | `sandbox-bench/TRACEBILITY.md` | 按需求 ID 映射 | 人工评审与脚本核对 | — |

> **重要约定**：普通 `go test ./...` 不会带上 `e2e` 构建标签，因此不会误触真实沙箱。Mock/Fake 结果只能用于验证逻辑，**不能冒充实机性能证据**。

## 2. 快速运行测试

在仓库根目录执行：

```bash
# 1. Go 全量单元/契约测试（强制不使用缓存）
cd sandbox-bench
go test -count=1 ./...

# 2. 与 CI 一致的竞态与覆盖率检查
go test -count=1 -race -cover ./...

# 3. 只跑某个包或某个用例（示例）
go test -count=1 -v ./internal/controller -run TestM4WarmupRunIsHomogeneousTraceableAndExcluded
go test -count=1 -v ./internal/report -run TestM5XNeighbor

# 4. Python Bridge 契约测试与静态检查
cd bridge/kuasar_e2b
python3 -m venv .venv          # 首次创建；也可使用 /tmp 下的独立 venv
.venv/bin/pip install -r requirements.txt
.venv/bin/ruff check .
PYTHONPATH=src .venv/bin/pytest -q
```

## 3. Go 测试套件一览（按模块）

测试文件命名规则：`xxx_test.go` 为通用测试，`m1/m2/m4/m5_test.go` 对应该里程碑引入的增量契约，`m8_psi_test.go` 对应 M8 归因采集契约。修改对应行为时，必须**先修改或新增测试并确认其失败**，再改实现。

| 模块 | 测试数 | 主要测试文件 | 核心测试用例与保护契约 |
|---|---:|---|---|
| `cmd/sandbox-bench` | 12 | `main_test.go`、`agent_daemon_test.go` | CLI 子命令参数与退出码、`validate` 不创建沙箱；`agent neighbors-daemon` 常驻保活、`flock` 互斥冷启动、孤儿进程防护 |
| `internal/config` | 22 | `config_test.go`、`m2_test.go`、`m4_test.go`、`m5_test.go` | 未知字段拒绝、默认值、release/SDK 固定、精确模板绑定、NUMA/存储能力门控、校准文件准入、凭据不入产物、v2/M5 矩阵校验 |
| `internal/domain` | 4 | `domain_test.go` | `TaskResult`/`MetricSample` JSONL 往返、失败与超时记录保留、`unsupported`/`unavailable` 不转零、NUMA 类型解析 |
| `internal/analyze` | 9 | `analyze_test.go` | P50/P95 计算、固定种子 bootstrap 置信区间、P99 样本门控、SLO Goodput、有效密度 `D_SLO`、核数加速比、NUMA 与邻居基线劣化 |
| `internal/report` | 18 | `report_test.go`、`m1_test.go`、`m2_test.go`、`m5_test.go`、`warmup_test.go`、`duration_validity_test.go` | core/density/neighbor/xneighbor 样本过滤、缺数据不生成误导图、离线统计可重复、预热样本排除、跨沙箱 P50/P95 伤害百分比、缺基线不填零 |
| `internal/controller` | 21 | `controller_test.go`、`m1/m2/m4/m5_test.go`、`mixed_test.go`、`pressure_test.go`、`tti_test.go`、`warmup_test.go` | 仅使用通用 SPI（`TestControllerUsesOnlyGenericSPI`）、实验级预热同构与隔离、TTI Create→Probe 口径、M5 邻居先就绪再建受害者、失败保留与逆序清理 |
| `internal/platform/fake` | 8 | `platform_test.go` | 内存 Fake 的 Create/Probe/Info/Delete 行为、可选能力 `unsupported`、幂等清理 |
| `internal/platform/kuasar` | 16 | `contract_test.go`、`m1_test.go`、`m4_test.go` | Create 经 UDS Bridge、模板精确映射、Domain 路由粘滞、Execute 600s deadline 转换、Create 成功但 Probe 超时处理 |
| `internal/guest` | 12 | `guest_test.go`、`agent_test.go`、`m2_test.go` | Agent 协议版本与令牌鉴权、任务超时与取消、邻居压力启停与首帧指标、Guest 指标快照 |
| `internal/workload` | 7 | `workload_test.go`、`v2_test.go` | 固定工作量常量、输入摘要稳定、五阶段单调时钟指标、交付物校验和、质量失败检出 |
| `internal/neighbor` | 22 | `cpu_test.go`、`memory_test.go`、`io_test.go` | CPU 占空比/burst/trace、内存驻留与带宽、元数据/数据 IO 限速与清理、`fdatasync` 写量与错误传播、阶段调度与混合压力 |
| `internal/calibrate` | 5 | `calibrate_test.go`、`m2_test.go` | 压力探针参数、L0–L3 校准向量、校准文件序列化 |
| `internal/collect` | 12 | `collect_test.go`、`m1_test.go`、`m8_psi_test.go` | cgroup v1/v2 读取、PSI `some`/`full` 解析、Host/Guest 采集器降级与 `unavailable` 质量标记 |

## 4. 测试夹具（`tests/fixtures/`）

单元测试通过注入 `Root` 或文件系统接口读取固定夹具，**绝不直接依赖开发机实时的 `/proc` 或 cgroup**：

| 目录 | 内容 | 用途 |
|---|---|---|
| `tests/fixtures/architecture/` | `host_amd64_stat`、`guest_arm64_stat` | 跨架构 `/proc/<pid>/stat` 字段解析（含进程名带空格/括号等边界） |
| `tests/fixtures/cgroup/` | `complete/`、`consistent/`、`inconsistent/`、`missing/` | cgroup CPU/内存/cpuset 完整、一致、冲突与缺失场景 |
| `tests/fixtures/proc/` | `single_numa/`、`dual_numa/` | `/proc/<pid>/status`、`task/<tid>/stat`、`numa_maps` 的 local/remote/spread 判定 |
| `tests/fixtures/golden/` | `task_results.jsonl`、`metric_samples.jsonl` | 端到端离线分析与报告生成的黄金输入 |
| `tests/fixtures/errors/` | `empty`、`permission_denied.txt` | 空文件、权限不足等错误分类 |
| `bridge/kuasar_e2b/testdata/` | `golden_create_request.json` | Bridge UDS 创建请求的黄金协议样例 |

## 5. Python Bridge 契约测试

[`bridge/kuasar_e2b/tests/test_contract.py`](../../sandbox-bench/bridge/kuasar_e2b/tests/test_contract.py) 保护控制面与上游 `e2b==2.25.1` SDK 之间的边界：

- `test_golden_create_request`：创建请求序列化与黄金样例一致；
- `test_protocol_mismatch_and_domain_required`：协议版本校验与多 Endpoint Domain 必填；
- `test_client_pool_and_sticky_lifecycle`：按 `(provider_key, placement_domain_id)` 池化客户端，生命周期操作粘滞原 Domain；
- `test_create_idempotency_does_not_duplicate`：重复 `Create` 幂等键不重复建箱；
- `test_sensitive_errors_are_redacted`：异常与日志不泄露 API Key/令牌；
- `test_create_after_kill_provisions_fresh_sandbox` / `test_create_after_external_death_provisions_fresh_sandbox`：沙箱死亡后重建新实例；
- `test_exec_preserves_600_second_deadline`：正式任务的 600 秒超时完整透传。

## 6. 真实环境 E2E 测试

E2E 位于 [`sandbox-bench/tests/e2e/`](../../sandbox-bench/tests/e2e/)，文件头带 `//go:build e2e`，通过 [`run.sh`](../../sandbox-bench/tests/e2e/run.sh) 统一构建静态 agent、按需拉起 Bridge 并执行：

| 用例 | 脚本参数 | 说明 |
|---|---|---|
| `TestE2EM0AndKuasar` | `m0` | 真实 Kuasar 站点创建、Probe、执行与清理最小闭环 |
| `TestE2EM1Core` | `core` | 真实环境核数柔性（EXP-CORE）链路 |
| `TestE2EM1Neighbor` | `neighbor` | 真实环境箱内邻居压力（EXP-NEIGHBOR）链路 |
| `TestE2EM2Density` | `density` | 真实环境多沙箱密度（EXP-DENSITY）链路 |
| `TestE2EM2DensityFakeSmoke` | `density-fake` | 使用内存 Fake 跑通密度编排，**不需要真实站点** |

运行真实 E2E 前必须：

1. 按 [ks-site 运维指南](../deploy/ks-site.md)确认站点、模板与 Bridge 就绪；
2. 设置 `SANDBOX_BENCH_E2E_EXPERIMENT=/path/to/experiment.yaml`（`density-fake` 除外）；
3. 如需脚本代起 Bridge，设置 `SANDBOX_BENCH_BRIDGE_CONFIG` 与 `SANDBOX_BENCH_BRIDGE_SOCKET`；
4. 注意 E2E 会创建真实沙箱并消耗 Host 资源，不要在正式实验测量窗口内并行运行。

## 7. 新增测试与需求追踪

1. 打开 [`sandbox-bench/TRACEBILITY.md`](../../sandbox-bench/TRACEBILITY.md)，查找需求 ID（如 `CFG-010`、`KS-001`、`STAT-004`）对应的测试 ID 与实现模块。
2. 新增需求时，先在追踪表登记新 ID（沿用 `UT-<模块>-<序号>` / `CT-<模块>-<序号>` 规则），再写失败测试。
3. 涉及 Guest Agent 或邻居守护进程的改动，除了同进程单元测试，还应检查跨进程/真实 CLI 路径——历史上“一次性 CLI 退出导致邻居 goroutine 被回收”的缺陷正是同进程单测未覆盖、由实机采样发现的（修复见 `3ef5501` 与 `agent_daemon_test.go`）。
4. 提交前运行 `go test -count=1 -race ./...` 与 Bridge `pytest`，不要用缓存结果代替实际回归。
