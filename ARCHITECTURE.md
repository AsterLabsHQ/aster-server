# aster-server 代码放在哪

生产代码分五层。下表中的路径相对 `internal/`。依赖从 L5 指向更低层，可以跨层向下。新增同层依赖前，先看能否通过已有接口完成。确有必要时，在 [门禁](internal/tools/archguard/packages.go) 登记有方向的包对。

| 层 | 目录 | 放什么 | 边界 |
| --- | --- | --- | --- |
| L5 接入与组装 | `api/`、`wiring/` | HTTP 路由、鉴权、请求校验和响应放在 `api/`。组装代码创建服务并把接口接到实现。现有组装文件仍在 `api/` 根目录。 | 不写业务决策，不直接执行 SQL。HTTP 模块之间不互相调用。 |
| L4 应用 | `app/command/`、`app/query/` | 命令协调跨领域操作和事务。查询按权限读取并组合数据。 | 命令不执行 SQL，写入交给表所有者。查询只执行只读 SQL。 |
| L3 领域 | `domain/<owner>/` | 单个领域的业务规则、状态变化和持久化。 | 每张表只有一个所有者，只有它能写。不同领域不得互相导入。 |
| L2 共享内核 | `kernel/` | 权限主体和目录、配置模型与解释引擎、公式求值、事件词汇。 | 不依赖领域端口，不放单个领域的业务流程。默认禁止 SQL。 |
| L2 领域端口 | `contracts/<领域>contract/` | 提供方发布的接口、DTO 及其构造和校验。 | 不做业务决策，不写 SQL，不访问外部资源。 |
| L1 技术设施 | `platform/` | 数据库连接与事务、时钟、文件存储、消息传输等通用能力。 | 不依赖业务包，只写平台自有表。 |

**L2 只有两处 SQL 例外。** `kernel/events` 负责事务发件箱和事件投影，只能写归属登记中标为 `eventkit` 的表。`kernel/authzread` 可以在锁内执行只读 SQL 复核权限。`kernel/authzsql` 只构造谓词，不执行 SQL。

## 增加一个功能

1. 先确定谁拥有要变更的状态。把规则和写入放进该领域。新增表时同步[表归属与写路径登记](docs/arch/architecture-guard.md)。
2. 若需要另一个领域的能力，由提供方在 `contracts/` 发布接口，组装时注入实现。一次操作需要协调多个领域时，在 `app/command/` 安排调用顺序和事务。只读列表或报表放进 `app/query/`。
3. 在 `api/<模块>/` 接入请求并转换响应。仓库根目录的 `api/` 存放 OpenAPI 等契约制品。`cmd/ones` 负责进程启动和参数解析，归入 L5。
4. 开发与测试工具放在 `internal/tools/`，不参与业务分层。生产逻辑不要依赖工具包。提交前运行 `make check-arch` 和 `go run ./cmd/archmap -check`，具体检查见[架构门禁](docs/arch/architecture-guard.md)。

## 尚未达到上述边界的地方

以下偏差已知，并按顺序消除。在此之前门禁按现状放行，但不能新增同类依赖。

| 偏差 | 现状 | 计划 |
| --- | --- | --- |
| 组装代码仍在 `api/` 根包 | 14 个 `*_composition.go`、agent 路由和配置请求校验还在 `internal/api` 根目录 | W1b 迁到 `wiring/`、`api/agent/`、`api/definition/` |
| L5 根包直接执行 SQL | `internal/api/crossspace_composition.go` 1 处，`cmd/ones/worker_metrics.go` 3 处，两个根包暂按 `SQLUnmanaged` 处理 | W1b、W2 迁出后改为 `SQLForbidden` |
| kernel 依赖 contracts | 16 个登记包对由 `kernel/configengine`、`kernel/configmodel` 等指向 `contracts/` | W3 把共用类型下沉到 kernel，或改为由提供方注入 |
| 生产入口依赖工具包 | `cmd/ones` 的基准测试子命令导入 `internal/tools/bench` | W2 拆出独立的基准测试入口 |
