# HTTP 与内部 RPC 契约

领域 Proto 和 OpenAPI 补注由公开的 [aster-proto](https://github.com/AsterLabsHQ/aster-proto) 维护。`common/` 定义共享协议，`business/` 和 `openapi/` 分别维护专用协议。维护仓导出时按原有的 35 个文件合并服务并校验完整描述符。本仓的[快照清单](../../tools/protogen/snapshot.json)固定来源提交和每个输入的 SHA-256。日常构建、生成和验证只使用本仓快照，无需另行检出契约仓或配置 GitHub 凭据。禁止手改快照。

更新输入时，使用公开检出和审查过的完整提交。脚本从指定 Git 对象导出到临时目录，忽略工作树中的其他文件，并拒绝覆盖已漂移的快照。新增文件或删除文件需单独审查布局。切回已知版本时传入原提交，连同服务端授权、基线与网关锁一起回滚。

```bash
git clone https://github.com/AsterLabsHQ/aster-proto.git "$REVIEWED_CHECKOUT"
make sync-proto PROTO_REPO="$REVIEWED_CHECKOUT" PROTO_REV="$FULL_SHA"
make proto check-proto
go generate ./internal/server
make check-contracts check-gateways
```

[api](../../api) 下每个领域的 `v1` 目录按模块定义服务、请求和响应。[公共模型](../../api/common/v1/models.proto)只承载跨域复用的结构。[扩展定义](../../api/common/v1/options.proto)记录查询与请求头的位置、必填和可空性、枚举拼写、组合方式、校验约束、operationId、成功状态和媒体类型。路径、方法和正文由 `google.api.http` 声明。[内部身份 RPC](../../api/identity/v1/identity.proto)单独保留，继续使用原包名、字段号、完整方法和双向 TLS。新增 HTTP 服务不额外监听 gRPC 端口。

## 干净检出与生成

仅运行或编译使用已提交的 Go 和 [OpenAPI 3.1](../../api/openapi.yaml)。重新生成需要 Go 1.26.12、GNU Make、protoc 36.1（含标准 include 目录）、Python 3.12 或更新版本及 venv。在仓库根目录执行以下 Linux x86-64 命令。其他平台选择对应的 protoc 发行包。契约检查还需 PowerShell 7。

```bash
export GOTOOLCHAIN=go1.26.12
tools=$(mktemp -d)
curl -fsSL https://github.com/protocolbuffers/protobuf/releases/download/v36.1/protoc-36.1-linux-x86_64.zip -o "$tools/protoc.zip"
echo "c4bc672d9d49214dc8cafdceadf4df92182d6ca8e3ec65a56b2d7de5602669b4  $tools/protoc.zip" | sha256sum -c -
unzip -q "$tools/protoc.zip" -d "$tools/protoc"
python3 -m venv "$tools/venv"
"$tools/venv/bin/pip" install -r tools/protogen/requirements.txt
export PATH="$tools/protoc/bin:$tools/venv/bin:$PATH"
make proto
go generate ./internal/server
make check-proto check-contracts check-wire
python -B tools/protogen/verify.py
```

[生成器](../../tools/protogen/generate.py)通过 `go tool` 使用 [go.mod](../../go.mod) 锁定的 protoc-gen-go、protoc-gen-go-grpc 和 Kratos v3 protoc-gen-go-http。Google API 注解取自同一版本的 Kratos 模块。无需全局安装 Go 插件。Kratos 对契约中没有正文的部分写操作会提示未声明 body，继续保持这些操作的原有语义。

1. 在维护仓修改领域模块的 Proto 和模型。新增字段分配新编号。删除字段时保留原字段号和名称为 `reserved`，检查枚举编号、零值、JSON 名称、缺省值与可空性。已发布的不兼容变更需要单独版本。
2. 同步的[文档补充](../../api/openapi)按模块和 operationId 提供标签、说明、例子、security、响应头和错误响应等信息。[投影器](../../tools/protogen/openapi.py)从描述符构造参数、正文、成功回复和组件。数据字段在 Proto 中定义。没有数据结构的条件校验使用文件级 constraint。禁止手改生成的 YAML、路由常量或 Go 消息。
3. `make proto` 先在临时目录从所有模块重建。可指定空的 `PROTO_OUT` 目录审阅输出。路由和权限改变时，更新对应的授权条目，运行 `go generate ./internal/server` 刷新[权限目录](../../api/permissions.md)，按[网关版本更新](../services.md#网关版本更新)同步双网关目录。依赖注入改变时再执行 `make wire`。
4. `make check-proto` 从空目录重建并逐字节检查缺失、过期及额外文件。独立的[操作清单](../../tools/protogen/baseline.tsv)和[组件摘要](../../tools/protogen/components.sha256)来自迁移前的提交 `4c94cbb0`。它们比较完整操作（含路径公共参数）、组件及文档其余部分的规范 JSON 摘要，忽略对象键顺序和 YAML 排版。[描述符锁](../../tools/protogen/descriptors.sha256)同时检测字段重编号、无 HTTP 绑定的内部类型和额外模块。
5. 生成命令不会自动更新这些基线。若确认要演进契约，单独审阅旧版与新版语义差异及网关授权边界，逐项记录获批的清单和摘要变更，保留迁移提交作为追溯依据。确认线上的字段兼容后以 `python -B tools/protogen/generate.py --update-descriptor-lock` 显式刷新描述符锁，审阅变动文件。同步调整[反例](../../tools/protogen/verify.py)涉及的用例，再跑检查。
6. `make check-contracts` 核对实际路由、授权、权限与 CLI。[黑盒测试](../../tools/protogen/verify.py)只复制输入，连续生成两次，在临时副本删除或破坏产物、增加模块、改字段编号和搜索绑定。它检查 Go、Kratos、策略路径和 OpenAPI 联动、旧基线拒绝以及恢复后的字节一致性。

## 路由与消息如何进入业务

[registerHTTP](../../internal/server/server.go) 为 `ones serve` 和独立服务创建授权动作。[Bind](../../internal/service/protohttp/server.go) 按原路由顺序与生成绑定一一关联，检查归属、重复和遗漏。每个服务只挂载自己负责的生成 handler。单独导出每个 Kratos handler 是为了保留原有字面路径与变量路径优先级。两侧网关仍根据同一策略导出的目录转发。[服务运行说明](../services.md)列出凭据边界和静态、动态发现的区别。

以 `/open/v1/projects/{projectId}/records/{recordId}/comments` 为例：

- POST 的 [Kratos handler](../../api/workitem/v1/collaboration_http.pb.go) 构造 `CreateRecordCommentRequest`，写入路径和参数并登记 body 目标。[生成服务](../../internal/service/protohttp/workitem.pb.go)通过 `invoke` 将请求中的路径交给原有授权动作。[CreateRecordComment](../../internal/service/workitem/record_comments.go)依次沿用凭据、大小、重复键与空值检查。[DecodeJSON](../../internal/service/route/json.go)在校验后填充具体的 `Body`，从其类型化字段构造严格 DTO 解码输入，交给原用例。成功结果进入 `RecordComment`，由生成 handler 的 Result 使用消息字段输出 201。
- GET 将 `ListRecordCommentsRequest` 的路径、limit 和 cursor 交给同一模块的 `RecordComments`。原用例的列表和游标进入 `RecordCommentPage`。[回归测试](../../internal/server/proto_contract_test.go)改变请求中的项目 ID、分页参数及回复中的正文和游标，分别核对用例收到的参数和最终 HTTP JSON。测试还核对匿名畸形正文先返回 401 且未被读取，有效身份下才进入原业务校验。

[参数适配](../../internal/service/protohttp/parameters.go)保留非法转义、重复值和非规范数字供原校验器判定，认证始终以 HTTP 凭据为准。[JSON 投影](../../internal/service/protohttp/json.go)保留键名、成员顺序、数组形状、显式 null 和字段缺省。optional 标量区分零值，oneof 表达变体。已绑定的标量从 PB 读取，int64 仍写为 JSON 数字。无法用浮点数无损表示的十进制值保留原数字拼写。开放数据和不能匹配字段的输入保留其 JSON 语义，未知字段仍由严格 DTO 校验。HTTP 错误、审计、Cookie 和 204 由原适配层处理。直接使用标准 protojson 的外部客户端需注意其 int64、枚举和缺省编码与此 HTTP 契约的差异。

## 迁移覆盖与例外

基线含 347 条路径、442 个操作和 856 个 schema。其中 849 个数据模型有具体生成消息，7 个命名的条件约束只参与校验。[结构测试](../../internal/service/protohttp/corpus_test.go)从发布的 schema 构造不同变体的负载，逐个核对消息字段和 JSON 往返结果。这些结构样本不替代需要有效授权与实际数据的业务测试。以下两个网关列可重复计数，包含健康检查。未经过任一网关的 12 个操作是 Agent 运行时、尝试和提问等专用入口，仍由身份域负责。

| 领域 | 操作 | 常规 | 特殊 | 业务网关 | 开放网关 |
| --- | ---: | ---: | ---: | ---: | ---: |
| identity | 90 | 83 | 7 | 77 | 12 |
| project | 110 | 110 | 0 | 110 | 2 |
| workitem | 99 | 95 | 4 | 99 | 47 |
| planning | 58 | 58 | 0 | 58 | 24 |
| insights | 85 | 84 | 1 | 85 | 24 |
| 总计 | 442 | 430 | 12 | 429 | 109 |

特殊操作仍有 HTTP 绑定。表单、模板、重定向、文件流和内容协商保留专用处理逻辑。

| 适配 | operationId |
| --- | --- |
| HTML | getAccountCenter、getAccountEnter、issueOrganizationSignInTicket |
| 303 | startOrganizationSignIn |
| 表单 | completeOrganizationSignIn（303）、issueApplicationAccessToken（OAuth） |
| YAML | getOpenAPI |
| multipart | createRecordImport |
| 文件下载或导出 | downloadRecordImportTemplate、downloadRecordImportErrors、exportRecords、exportMetricChartCSV |

11 处开放对象使用 `map<string, google.protobuf.Value>`。它们包括错误详情、事件类型的 schema 与例子、订阅事件数据、空间与项目配置审计详情、定义发布变更前后快照、关联视图的可读值、记录历史事件数据和图表布局。其余具有约束的映射、嵌套数组和变体使用对应的具体类型。[序列化测试](../../internal/service/protohttp/json_test.go)覆盖示例、数字精度、空值、枚举与变体。
