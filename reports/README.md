# 正式报告库（reports/）

本目录是 bindu **唯一的入库报告归档目录**，位于仓库根目录，与代码目录 `sandbox-bench/` 平级。这里只保存经过审查、可独立阅读的精简报告；原始 run（JSONL、manifest、指标样本）保存在本地 `sandbox-bench/runs/`，已由 `.gitignore` 排除，可通过实验配置复跑再生。

报告中的性能数字必须能追溯到原始 `manifest.json` 和 `task_results.jsonl`，不得用手工估算或缺失点插值补齐。

## 批次索引

| 批次目录 | 覆盖里程碑 | 主报告 | 状态与说明 |
|---|---|---|---|
| [`2026-12-11-v4.1/`](2026-12-11-v4.1/summary.md) | M4 + M5（勘误）+ M6 + M7/M7b + M8 | [`summary.md`](2026-12-11-v4.1/summary.md) / [`report.html`](2026-12-11-v4.1/report.html) | **当前最新完整报告**：新增 M7b CPU 扩展曲线与 M8 分阶段 PMU/PSI 资源归因 |
| [`2026-12-11-v4/`](2026-12-11-v4/summary.md) | M4 + M5（勘误）+ M6 + M7 | [`summary.md`](2026-12-11-v4/summary.md) / [`report.html`](2026-12-11-v4/report.html) | SMT 感知绑核隔离：CPU 2 邻居 P50 劣化从 +111.8% 降至 +30.4%（SLO 6/6） |
| [`2026-12-11-v3/`](2026-12-11-v3/summary.md) | M4 + M5（勘误）+ M6 | [`summary.md`](2026-12-11-v3/summary.md) / [`report.html`](2026-12-11-v3/report.html) | 修复一次性 CLI 导致邻居未保活的缺陷（`3ef5501`），给出真实稳态争抢结论 |
| [`2026-12-11-v2/`](2026-12-11-v2/summary.md) | M4 + M5（初版） | [`summary.md`](2026-12-11-v2/summary.md) | 首次完成 M5 150 任务；**注意**：其 M5“跨沙箱影响小”结论已在 v3 勘误（邻居进程未持续保活），仅反映启动瞬时争抢 |
| [`2026-12-09-v2/`](2026-12-09-v2/summary.md) | M4 v2 | [`summary.md`](2026-12-09-v2/summary.md) | M4 三实验正式批次与 neighbor attempt0/attempt1 重试合并偏差记录 |

## 核心数字与口径（M4 v2）

平台：`kuasar_sandbox release-v0.2.2`，经 kuasar-e2b bridge（上游 `e2b==2.25.1`）连接；正式负载 WL-MIX v2（SLO 90 s，成功率门禁 ≥ 0.99）。

| 实验 | 正式任务 / 成功 | success rate | cells 与拆分 | TEL 中位 / P95 |
|---|---:|---:|---|---:|
| EXP-CORE | 150 / 150 | 1.000 | 15 cells = 3 vCPU × 5 runs；每 cell 10 任务，每核数 50 | 65.7 s / 73.7 s |
| EXP-DENSITY | 350 / 350 | 1.000 | 15 cells = 3 D × 5 runs；D=1/2/4 分别 50/100/200 任务 | 104.9 s / 120.4 s |
| EXP-NEIGHBOR | 380 / 380 | 1.000 | 95/95 cells = 19 组合 × 5 runs；每 cell 4 任务 | 85.0 s / 91.3 s |

M4 定位：EXP-CORE=核数柔性，EXP-DENSITY=同机对称密度争抢，EXP-NEIGHBOR=**单沙箱资源柔性/箱内共驻压力**（干扰进程在受害者 VM 内，不能外推跨沙箱结论）。

成功率与 SLO 必须分开解释：density `slo_pass=149/350`，neighbor `slo_pass=346/380`；neighbor 高压力级尾部越过 90 s 是预期测量现象，不影响其成功率 1.000 的事实。

EXP-NUMA 不出图：验证机只有单 NUMA，缺少 local/remote/spread 对照所需硬件和 Guest RAM 放置证据，按规格保留缺口，不伪造。

## M5–M8：跨沙箱争抢、绑核隔离与归因

M5 在同一宿主机部署 1 个 Victim VM 和 k 个独立 Neighbor VM，邻居先就绪并持续施加 L2 压力，再运行 Victim 的 WL-MIX v2。正式配置为 count=0/1/2/3、cpu/memory_bandwidth/fsync、5 runs、每 cell 3 任务，共 50 cells / 150 任务。复跑命令见[实验指南](../docs/usage/experiments.md#m5-exp-xneighbor跨沙箱非对称邻居争抢)。

- **M5 勘误与 M6 稳态保活**：早期一次性 CLI 在输出首帧指标后退出，导致后台压力 goroutine 被终止（v2 数字因此偏小）。修复为每 VM 常驻 `agent neighbors-daemon`（`3ef5501`）后，M6 实测 CPU 2 邻居使受害者 P50 +111.8%（SLO 0/6），fsync 5 邻居 +42.4%。
- **M7/M7b 绑核隔离**：受害者独占物理核 0/1（含超线程兄弟 4/5），邻居限制在物理核 2/3，CPU 2 邻居 P50 劣化降至 +30.4%；内存带宽（6 邻居 +19.8%）与 fsync（4 邻居 +44.8%）在绑核后仍显著，需独立 IO/内存限流。
- **M8 阶段与资源归因**：在 v4.1 中新增 `xneighbor-m8-attribution.json`、`xneighbor-m8-phase-attribution.csv` 与对应 SVG，拆解各阶段 CPU/内存/IO 等待构成。

## 偏差与方法说明（2026-12-09-v2）

1. **neighbor 重试—合并**：attempt0 有 365 条记录（360 条正常成功、5 条尾部 infrastructure `platform_error`）；attempt1 为完整干净的 380/380，覆盖 95/95 cells，因此最终采用 attempt1，attempt0 仅保留为偏差证据。详见[重试—合并方法论](../docs/usage/experiments.md#重试合并方法论)。
2. **矩阵勘误**：runner 实际合法矩阵为 idle/L0 加 6 类非 idle×L1-L3，共 19 组合（非早期估算的 28 组合），故为 `19×5=95 cells`、`95×4=380 tasks`。
3. **ks-site 重启恢复**：实验期间容器重启一次，按固定 veth/nftables 网络流程恢复并重建模板，恢复后重新通过 API 与真实链路探针验收。见[运维指南](../docs/deploy/ks-site.md#容器重启后的固定恢复流程)。

原始 run（仅本地存在）：

- `../sandbox-bench/runs/exp-core-v2/`
- `../sandbox-bench/runs/exp-density-v2/`
- `../sandbox-bench/runs/exp-neighbor-v2-attempt0/`（偏差证据）
- `../sandbox-bench/runs/exp-neighbor-v2-attempt1/`（M4 neighbor 最终数据源）
- `../sandbox-bench/runs/exp-xneighbor-v2-merged/`（M5 主跑 114 + 补跑 36 合并源）

## 归档规范

1. **位置固定**：所有入库报告必须放在仓库根目录 `reports/<YYYY-MM-DD-标签>/`，**不要**在 `sandbox-bench/`、`docs/` 或 `deploy/` 下新建报告目录。同一天已有标签时使用新的语义化标签，不覆盖历史目录。
2. **标准结构**：

   ```text
   reports/<YYYY-MM-DD-标签>/
   ├── summary.md                    # 配置/平台、样本量、成功率、SLO、统计口径、偏差
   ├── <experiment>-task_results.csv # 每个已归档实验一份逐任务明细
   └── *.svg                         # 有数据支撑的分布/分维度图（可选 report.html / provenance.json）
   ```

3. **离线生成**：在 `sandbox-bench/` 执行 `sandbox-bench report --run runs/<run> --output ../reports/<YYYY-MM-DD-标签>` 生成基础产物，再补充 `summary.md` 的偏差与结论说明；归档过程不会重新执行实验。
4. **新增批次后**：在本文件“批次索引”表中追加条目，保持历史报告只读。

归档检查清单：

- [ ] `summary.md` 写明批次、平台 release、Bridge/SDK、负载版本、run 来源和生成时间。
- [ ] 每个实验列出 cells、independent_runs、tasks_per_cell 及 density worker 乘数，任务总数可由矩阵复算。
- [ ] 成功率分母包含失败/超时/基础设施异常；`valid`、`quality_pass`、`slo_pass` 分开报告。
- [ ] 分位数附样本量；置信区间记录置信水平、bootstrap 次数和种子；P99 样本不足时不输出。
- [ ] 重试合并、矩阵勘误、站点重启、采集降级、能力缺口和 SLO 越线全部披露。
- [ ] CSV 行数与摘要任务数一致，SVG 只消费相应有效数据；无 NUMA 等能力时明确缺图原因。
- [ ] 不包含凭据三件套内容、敏感环境变量、完整原始 run 或 `.sandbox-bench/` 状态。
- [ ] 使用相对路径互链，原始 run 路径写为 `../sandbox-bench/runs/...`，不假设新克隆已存在。
