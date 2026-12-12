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
- `internal/tools/testworld/` 为测试提供夹具。工具和夹具自身的依赖、外部测试的特殊依赖按包对登记。`cmd/ones` 到 `internal/tools/bench`、再到 `internal/api` 沿用已登记的基准测试入口。
- 无法归类的本地包、`internal/`、`cmd/`、`api/` 下的嵌套 Go 模块，以及对已退役 `internal/store` 的直接或传递依赖都会导致失败。

## SQL 与表归属

门禁通过 Go 类型识别 `database/sql` 和 pgx 的执行入口，再解析 SQL，核对[当前表归属](table-ownership.yaml)。L1 只能写平台表，L3 只能写本领域的表。L4 的 `app/command` 禁止执行 SQL，`app/query` 只读。L2 默认禁用 SQL，只有 `kernel/events` 可写 `eventkit` 自有表，`kernel/authzread` 只读。

L5 的 HTTP 子包和 `internal/wiring` 禁止直接执行 SQL。`internal/api` 根包和 `cmd/ones` 作为现有组装入口，仍沿用原有的 `SQLUnmanaged`，门禁不检查这两个包的 SQL。新代码请将查询放入应用查询包，写入交给表所有者。

检查覆盖常量、已知片段的拼接、未重新赋值或取地址的局部变量、已登记函数的传递写入和 `CopyFrom` 的目标表。`kernel/authzsql` 的构造器只能在已登记的谓词位置使用。无法静态确定的语句、表名或执行方式会在调用点报错。这里检查的是 SQL 执行，数据库角色在运行时控制实际权限。

门禁还会把[活跃写路径登记](active-write-paths.yaml) 中批准的变更应用到[冻结表归属](table-ownership-frozen.yaml)，与当前迁移文件摘要、表、触发器、外键和维护写路径比对。负向自测用临时模块和 SQL 夹具验证越层导入、跨所有者写入和结构漂移都会被拒绝。

## 清单发生变化时

先检查源代码与登记是否一致，再从仓库根目录运行以下命令并审阅差异。

```sh
go run ./cmd/archmap -out docs/arch
go run ./cmd/archmap -check
```

[依赖图](dependency-map.md)和冻结表归属取自 Git 提交 `0fbf046dd4dd3e15ed7c62a4e078aa89d94a58f5`，本地必须能归档该提交。历史路径按当时的源码保留。当前表归属和[锁与游标清单](lock-and-cursor-inventory.md)取自工作树。生成器不会替你批准或改写活跃写路径登记。
