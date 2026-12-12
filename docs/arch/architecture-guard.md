# 架构门禁

代码应放在哪一层，见[仓库架构说明](../../ARCHITECTURE.md)。在仓库根目录运行以下检查，无需连接数据库。

```sh
make check-arch
go run ./cmd/archmap -check
```

第一条通过 `scripts/task.ps1` 运行 [archguard 测试](../../internal/tools/archguard/)。也可以直接运行 `go test -count=1 ./internal/tools/archguard/` 查看失败详情。第二条在内存中重新生成四份清单，与仓库中的文件逐一比较。

## 包依赖

`TestArchitecture` 先运行 `go list -json`，按路径前缀判断层级。它检查生产代码、包内测试和外部测试的本地导入，报告源包、目标包和违规原因。检查范围取决于当前的 GOOS、GOARCH、CGO 和构建标签。

- 低层不能依赖高层。同层按 [`sameLayerEdges`](../../internal/tools/archguard/packages.go) 中的有向包对放行，反向依赖需要独立登记。根目录 `api` 沿用 L2 契约分类。
- `internal/tools/` 只接受 `allowedTool` 逐包列出的工具和夹具。子包不继承许可。工具和夹具自身的依赖、外部测试的特殊依赖按包对登记。`cmd/ones` 到 `internal/tools/bench`、再到 `internal/api` 沿用已登记的基准测试入口。
- 无法归类的本地包、`internal/`、`cmd/`、`api/` 下的嵌套 Go 模块，以及对已退役 `internal/store` 的直接或传递依赖都会导致失败。
- 上述三个源码根目录和维护 SQL 扫描所需的 `internal/domain`、`internal/kernel/events` 都必须存在。遍历失败时门禁报告具体路径。

## SQL 与表归属

门禁用[同一份方法签名表](../../internal/tools/archguard/sql_signatures.go)识别 `database/sql`、pgx 和 pgconn 的具体类型、结构接口及方法值，再解析 SQL，核对[当前表归属](table-ownership.yaml)。无法证明语句的受控入口和脱离直接调用的方法值会被拒绝。L1 只能写平台表，L3 只能写本领域的表。L4 的 `app/command` 禁止执行 SQL，`app/query` 只读。L2 默认禁用 SQL，只有 `kernel/events` 可写 `eventkit` 自有表，`kernel/authzread` 只读。

L5 的 HTTP、`internal/wiring` 和 `cmd/ones` 均禁止直接执行 SQL。V0 仅保留 [4 个单次许可](../../internal/tools/archguard/sql_sites.go)，其中跨空间组装 1 处，worker 积压观测 3 处。复制、改写或删除调用后仍保留许可都会导致失败。V2 迁出时同步移除对应许可。

禁止声明实现 `pgx.QueryRewriter` 的类型。声明检查覆盖生产代码，以及默认构建和 `integration,minio,media_sandbox` 标签组合下的包内、包外测试。同一声明按物理文件和位置去重。受管 SQL 调用也禁止传入静态类型为 `pgx.NamedArgs`、`pgx.StrictNamedArgs` 或实现该接口的参数，含经 `database/sql` 传递的参数。否则驱动可以在门禁解析后改写语句。

事务控制集中在 `internal/platform/db`。业务使用 `ReadWrite`、`ReadOnly` 和 `WithSavepoint`。其余包禁止直接调用 database/sql、pgx 的 `Begin*`、`Commit`、`Rollback` 或直接管理托管事务，禁止自行设置事务参数或执行保存点命令。含 `Commit` 或 `Rollback` 的 `() error`、`(context.Context) error` 接口与泛型约束，以及取用事务方法值，均在声明或取值处拒绝。现行树已有的直接操作由账本逐点冻结。目标夹具没有这些许可。

登记为 `SQLUnmanaged` 的工具和测试辅助包对直接 SQL 调用和 SQL 方法值统一免检。生产入口到 bench 的导入已冻结，在 V2 清零。事务 API 和禁止声明改写器的规则单独执行，工具也适用。

检查覆盖常量、已知片段的拼接、未重新赋值或取地址的局部变量、已登记函数的传递写入和 `CopyFrom` 的目标表。`kernel/authzsql` 的构造器只能在已登记的谓词位置使用。无法静态确定的语句、表名或执行方式会在调用点报错。这里检查的是 SQL 执行，数据库角色在运行时控制实际权限。

门禁还会把[活跃写路径登记](active-write-paths.yaml) 中批准的变更应用到[冻结表归属](table-ownership-frozen.yaml)，与当前迁移文件摘要、表、触发器、外键和维护写路径比对。负向自测用临时模块和 SQL 夹具验证越层导入、跨所有者写入和结构漂移都会被拒绝。

## 清单发生变化时

先检查源代码与登记是否一致，再从仓库根目录运行以下命令并审阅差异。

```sh
go run ./cmd/archmap -out docs/arch
go run ./cmd/archmap -check
```

[依赖图](dependency-map.md)和冻结表归属取自 Git 提交 `0fbf046dd4dd3e15ed7c62a4e078aa89d94a58f5`，本地必须能归档该提交。历史路径按当时的源码保留。当前表归属和[锁与游标清单](lock-and-cursor-inventory.md)取自工作树。生成器不会替你批准或改写活跃写路径登记。

## V0 迁移清单

CI 的 `check-arch` 在 `TestArchitecture` 中逐项校验 [migration](migration/) 下的七份 JSON。以下两条命令分别用于只读检查和显式生成。生成仍会执行 SQL 归属、登记使用和预算历史检查。仅在批准变更后更新清单并审阅差异。

```sh
go test -count=1 -run '^TestArchitecture$' ./internal/tools/archguard
go test -count=1 -run '^TestArchitecture$' ./internal/tools/archguard -args -migration-out=docs/arch/migration
```

- `packages.json` 按默认构建列出仓内包及其直接依赖。生产、内测和外测分别为 `imports`、`test`、`xtest`。同层、工具登记必须有生产使用者，外测登记必须有外测使用者。另用 `integration,minio,media_sandbox` 检查带标签的测试。逐文件核对受管目录，默认类型扫描未覆盖的生产文件会失败。
- `owners.json` 保留当前表、例程、触发器及其写集。外键和维护路径继续由原有 SQL 登记核验。
- `routes.json` 按真实安装顺序从 1 编号。凭据使用整数位集，scope 保留外层 OR 和内层 AND，区分 `null`、`[]`、`[null]` 和 `[[]]`。Go overlay 只在 API 测试编译期间访问私有守卫。每条禁止 run 凭据的路由都要返回守卫专有的拒绝原因，普通认证的 401 无法通过。`permissions.json`、`processes.json` 和 `workers.json` 分别记录权限、进程和工作流 worker。
- `debt.json` 的 `importSites` 每项按空格分隔类别、构建身份、源文件和目标包。`sqlSites` 按文件、限定函数、owner、方法保留重复次数。旧 domain、command 可在同一函数内修改 SQL 文本，仍逐点检查表归属和效果。回调限定名保留父级路径、可用的外层绑定、被调函数和参数位置。同名兄弟按出现顺序编号，包括没有 SQL 的回调。4 个入口和 5 个 query 锁点另附 SHA-256，绑定标准化调用和解析后的 SQL。锁点登记模块名不赋予写权。
- `sqlSites` 中的 `transaction:` 项单独限制事务操作次数。V0 的 255 条事务控制约束只统计非测试 Go 文件。测试变体的声明检查不重复计算生产 SQL 或事务额度。SQL 形式的事务控制还保留同一调用内各操作的顺序和重数，例如 `transaction:QueryRowContext:set_config+set_config`。旧 domain 中这类调用同时占用普通 SQL 额度和事务额度，减少一种额度不能增加另一种。普通 query 读取不占额度。

### 合并与搬迁操作

校验器沿 Git 第一父链逐版检查债务只减不增，最终核验 V0 首版固定摘要。仅当最早引入账本的是双亲合并、第一父没有账本且第二父有账本时，继续沿第二父的第一父链回放。合并结果与第二父相同则去重，不同则检查该次变化。浅克隆、Git 读取失败、摘要不符均报错。禁止重置摘要。

1. 首次引入账本的 PR 保留 V0 及各波提交，用合并提交保留侧支历史。侧支各版相对前一版生成。某次搬迁后，下一版只减债就不传改名参数。
2. 已有账本时，普通 PR 的合并结果只与最新第一父比较。用旧路径前缀到新路径前缀的 JSON 对象记录相对该基线的**完整净映射**。在生成命令末尾加 `-migration-renames=<仓库相对路径>`。每次传参整体替换，无参清空。映射按目录边界一次投影 SQL 文件、导入文件及目标包。
3. 同一普通 PR 先从 A 搬至 B 再减债，最终版仍传 A→B。若继续搬至 C，**最后一次生成前，分支已提交的账本必须仍是 A 版**。如果已经提交 B 版，先把中间账本变更折入最终变更，使已提交账本回到 A 版，再相对最新第一父一次生成 A→C。也可以拆成两个 PR。直接在 B 版上生成 A→C 会使本地校验找不到 B 版键的映射。主线更新后重新核对净映射，并在模拟合并提交上运行只读检查。
4. 如果 B 已合入主线，下一个 PR 只传 B→C。纯减债不传参数。缺必要映射、路径冲突、换 owner 或同键超额均失败。V7 删除迁移清单、生成器、历史检查和临时许可。

## 目标规则摘录

V0 只在临时模块运行目标检查。V1 在同一次改动中切换扫描路径，并移除现行分类。

| 来源 | 允许 | 拒绝 |
|---|---|---|
| 模块 http | 本模块 app、domain 的值类型及常量、api 内核、允许的 contract 与 kernel 值 | store、其他模块的 app 或 domain、直接调用 domain 规则、分散注册路由 |
| 模块 app | 本模块 domain、允许的 contract、access、技术能力及注入接口 | 直引 store、直接 SQL、外模块实现。由 wiring 注入存储 |
| contract | DTO、窄端口和参数中的 `*sql.Tx` | 发布 SQL 常量或拼接片段。共享 SQL 谓词只允许来自 access/predicate |
| query | 普通只读投影 | 行锁、写入、序列变更和不透明调用，含包级初始化闭包 |

模块包名为模块名加角色名。app、domain、http 最多有一层主题子包，其他模块角色没有子包。
