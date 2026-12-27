# HTTP 与内部 RPC 契约

本仓直接导入 [aster-proto](https://github.com/AsterLabsHQ/aster-proto/tree/3a9aeeebd52cbeaa0fcc9ab0e52410617b323912) 发布的 Go 包。[go.mod](../../go.mod) 固定公开版本，[go.sum](../../go.sum) 校验内容。服务端不保存协议源文件或生成副本，不调用协议编译器和生成插件。客户端可以通过同一模块的别名使用同一个 Go 类型、字段编号与反射描述符。

| Go 包，相对 `github.com/AsterLabsHQ/aster-proto/` | 在服务端的用途 |
| --- | --- |
| `common/v1`、`common/<领域>/v1` | 消息、字段扩展和 108 个共享 HTTP 操作 |
| `business/<领域>/v1`、`business/common/v1` | 402 个业务网关专用操作及相关模型 |
| `openapi/oauth/v1` | 令牌交换和成功响应 |
| `business/support/agent/identity/v1`、`business/support/agent/workitem/v1` | 13 个专用 Agent 操作 |
| `business/support/identity/v1` | [内部身份 RPC](../../internal/server/identity_rpc.go) 的客户端、服务端和消息，在 `dynamic` 和 `k8s` 模式下使用双向 TLS |

## 升级与检查

Go 1.26.12、GNU Make 和 PowerShell 7 可直接运行以下检查。不需要同级仓库、工作区文件、私有凭据或生成步骤。

```bash
export GOWORK=off
go mod download
go mod verify
make check-proto check-contracts check-arch check-gateways
go test -count=1 -v ./internal/server -run '^TestProtoHTTPTypes$'
```

1. 在维护仓评审消息、方法、HTTP 注解和补注，检查字段编号、预留字段、枚举、JSON 拼写、可空性和网关授权范围。待公开完整提交可用后，以 `go get "github.com/AsterLabsHQ/aster-proto@$FULL_SHA"` 选择版本，执行 `go mod tidy`，核对版本、校验和及[网关认可的完整提交](../../tools/protogen/revision)。禁止用本地替换或未发布依赖交付。
2. [OpenAPI 3.1](../../api/openapi.yaml) 保存经评审的契约原文，供 HTTP 嵌入、契约制品和独立检查使用。只有批准的协议变化才从维护仓审查过的投影更新此文档。目录 `tools/protogen` 只存审查数据，网关同步脚本依赖其中[授权顺序表](../../tools/protogen/baseline.tsv)的固定路径。[文档门禁](../../api/baseline_test.go)比较文档字节、每个操作及公共参数、各组件和其余文档的规范 JSON 摘要。
3. [依赖门禁](../../tools/archguard/proto_test.go)比对维护仓携带的原始[合并描述符锁](../../tools/protogen/descriptors.sha256)、授权表和组件锁，检查本地生成痕迹与可执行文件依赖。[注册表检查](../../internal/server/imported_contract_test.go)对实际链接的 63 个文件描述符执行确定性序列化，逐个核对[运行时摘要](../../tools/protogen/registry.sha256)，包括无 HTTP 绑定的类型和内部身份服务。该清单只覆盖服务端实际导入的包。额外的客户端转发视图不参与服务端构建。
4. 所有检查只读。新增、删除或修改协议时，核对请求与响应的字段、类型和约束，单独评审受影响的锁和基线。检查失败不能自动批准新协议。修改路由或权限后运行 `go generate ./internal/server` 更新[权限文档](../../api/permissions.md)，按[网关版本更新](../services.md#网关版本更新)核对两个入口。依赖注入有变化时执行 `make wire check-wire`。回滚须一起恢复模块锁、契约基线、授权与网关版本。

## 仅导出 OpenAPI 文档

服务构建、普通测试和 `make check-proto` 不用 Python。[CI](../../.github/workflows/ci.yml) 单独复验整个投影，再移走已有 YAML，验证可以从空白重建。复现这一步时在仓库外创建 Python 3 虚拟环境。

```bash
export GOWORK=off
docenv=$(mktemp -d)
python3 -m venv "$docenv"
"$docenv/bin/pip" install --only-binary=:all: -r tools/openapi/requirements.txt
export PYTHON="$docenv/bin/python"
make check-openapi
make openapi OPENAPI_OUT="$docenv/rebuilt.yaml"
cmp api/openapi.yaml "$docenv/rebuilt.yaml"
```

[导出器](../../tools/openapi/render.py)校验模块路径、版本、Go 校验和及缓存完整性，拒绝本地替换。[独立命令](../../cmd/openapi/main.go)通过服务使用的原生 Go 包读取描述符，以管道传给导出器。导出器在内存解析扩展，使用同一模块的 [tools/layout.json](https://github.com/AsterLabsHQ/aster-proto/blob/3a9aeeebd52cbeaa0fcc9ab0e52410617b323912/tools/layout.json) 恢复顺序，调用[投影器](https://github.com/AsterLabsHQ/aster-proto/blob/1910d56/tools/projection.py)读取 28 份[补注](https://github.com/AsterLabsHQ/aster-proto/tree/1910d56/annotations)。不读取邻接仓、不创建协议代码或中间描述符文件。`make check-openapi` 只比较字节，缺失或不一致即失败。省略 `OPENAPI_OUT` 的 `make openapi` 可从头写出 `api/openapi.yaml`，不会更新任何批准基线。

原 `aster-server/api` 根包只嵌入 YAML。曾使用域子包的 Go 调用方须按上表切换到公开消息包。原业务 gRPC 桩从未在进程中提供业务 RPC，HTTP 调用地址与权限不变。只有内部身份服务注册 gRPC，仍使用 `/aster.identity.v1.Identity/Authenticate`。

## 路由与消息如何进入业务

[授权声明](../../internal/server/authorization_http_routes.go)引用生成的 Kratos 操作常量，例如 `routeauth.HTTP(workitempb.OperationCollaborationAPICreateRecordComment)`。[HTTP](../../internal/service/route/operations.go)读取 `google.api.http` 和共享操作扩展。分拆后的互补服务在描述符中带 Business、OAuth 或 Control 前缀，线上 RPC 名保持不变。

[注册表](../../internal/service/protohttp/registrations.go)将 45 个原生 `Register…HTTPServer` 注册到不监听的 Kratos 路由器。Kratos v3 的 `WalkHandle` 给出整个服务器，故通过公开的 `mux.Router.Walk` 和 `Route.GetHandler` 取得单条处理函数。[Bind](../../internal/service/protohttp/server.go)校验归属、重复和遗漏。[registerHTTP](../../internal/server/server.go)只在真实入口挂载本域操作，沿用授权表的首次匹配顺序，避免归档、回收站等字面路径落入 ID 模板。

生成的处理函数构造类型化请求，设置线上 operation 并校验返回类型。注册器的终端中间件接管调用，因而注册时无需另写逐方法服务桩。每次请求仅执行一次真实入口的中间件和对应鉴权动作。绑定阶段只记录正文目标，不能提前读取正文或调用请求的 Validate 方法。

以 `POST /open/v1/projects/{projectId}/records/{recordId}/comments` 为例，[领域适配](../../internal/service/workitem/record_comments.go)在凭据、大小、重复键与空值检查后由 [DecodeJSON](../../internal/service/route/json.go) 填充 `CreateRecordCommentRequest.Body`，再将字段投影给严格 DTO 解码器。成功结果经 `RecordComment` 以 201 返回。[往返测试](../../internal/server/proto_contract_test.go)核对路径、分页参数、请求和回复字段，并验证匿名畸形正文先返回 401 且未被读取。

[参数适配](../../internal/service/protohttp/parameters.go)保留非法转义、重复值和非规范数字供原校验器判定，认证始终以 HTTP 凭据为准。[JSON 投影](../../internal/service/protohttp/json.go)保留键名、成员顺序、数组形状、显式 null 和字段缺省。optional 标量区分零值，oneof 表达变体。已绑定的标量从 PB 读取，int64 仍写为 JSON 数字。无法用浮点数无损表示的十进制值保留原数字拼写。开放数据和不能匹配字段的输入保留其 JSON 语义，未知字段仍由严格 DTO 校验。HTTP 错误、审计、Cookie 和 204 由原适配层处理。直接使用标准 protojson 的外部客户端需注意其 int64、枚举和缺省编码与此 HTTP 契约的差异。

## 请求和响应中的必填信息

- 自动化规则和模板都提交 `actions` 数组。每个条件通过 `operator` 选择操作，需要操作数时提交 `value`。写入时，省略的 `operator` 和 `conditionMatch` 分别取 `eq` 与 `all`。返回的规则与模板包含这两个配置项。状态转换动作和集合的状态筛选对绑定命名工作流的类型必填 `workflowId`，未绑定的类型省略该字段。触发器和集合筛选的条件见[自动化事件](../../api/events.md)。
- 编辑项目视图且 `mode` 为 `board` 时，必须提交 `board` 对象。`{}` 表示无看板设置。受限编辑者须原样提交可见设置，无可见设置时提交 `{}`，隐藏设置保持不变。创建视图或编辑其他模式的视图时无需提交 `board`。
- 项目视图和全景视图的 `scope` 默认是 `condition`，固定范围视图更新时必须提交 `fixed`。替换视图或度量看板权限时，`grants` 和 `groupGrants` 都要提交完整名单，空数组表示清空。
- 更新项目设置时必须提交 `name` 和 `expectedName`。`accessRequestsEnabled` 为可选布尔值，省略时保持当前设置，单独改名不会改变访问申请策略。
- 更新应用项目授权时必须同时提交 `role` 和布尔值 `automationAssign`。`viewer` 只能提交 `false`。
- 替换跨空间字段绑定时，每条绑定必须包含 `candidateScope` 对象。`{}` 表示不限制候选范围，缺省或 `null` 均无效。响应中的每条绑定也包含 `candidateScope`，无限制时返回 `{}`。
- 空间审批策略的 `revision` 和 `expectedRevision` 从 1 开始。
- 从项目创建模板或重新采集草稿时，`projectId` 与 `capturePreviewHash` 必须成对提交。摘要来自当前操作者对该项目的预览。组织工作日历的 `standardDailyMinutes` 为 1 至 1440 的整数，预览内嵌的日历使用同一约束。
- 度量查询使用有序的 `dimensions` 数组（1 至 4 项），省略时统计总计。`object` 默认是 `work_item`。结果桶的 `keys` 按维度排列，缺失值为 `null`，总计的数组为空。
- 工作项评论标识采用小写 UUIDv7。已规范化的工作流节点带有 `assigneeMode` 和 `defaultScheduleMode`，默认值为 `role_linked` 和 `node_total`。组织的 `slug`、`createdAt` 和 `updatedAt` 以及组织成员的 `createdAt`、`updatedAt` 和 `joinedAt` 均为非空值。

## 迁移覆盖与例外

[基线](../../tools/protogen/baseline.tsv)含 429 条路径、544 个操作和 1016 个 schema。其中 1006 个数据模型有具体生成消息，10 个命名的条件约束只参与校验。[结构测试](../../internal/service/protohttp/corpus_test.go)从发布的 schema 构造不同变体的负载，逐个核对消息字段和 JSON 往返结果。这些结构样本不替代需要有效授权与实际数据的业务测试。以下两个网关列都计入 108 个共享操作，包含健康检查。两个网关都不转发的 13 个专用操作中，身份服务负责 12 个智能体运行时、执行和提问操作，工作项服务负责运行中的智能体调用工具（`callAgentRunTools`）。成员调用工具（`callMemberTools`）只经业务网关，须用成员令牌。

添加和移除评论表情只经业务网关，要求成员身份。评论回复和文件沿用评论读写接口。

项目访问申请的入口、提交、列表、详情、审批和撤回只经业务网关，仅限当前组织的有效自然人成员。普通空间成员无法通过项目列表发现项目，申请开关默认关闭。开启后，空间成员可凭链接查看项目名称和本人的申请状态。关闭后仍可处理已有申请。启用前须先升级收件箱及通知偏好客户端，使其能识别 `project_access_review` 和 `project_access_result`。

跨项目移动的 `previewRecordMove` 和 `moveRecord` 只经业务网关，要求成员身份。被阻塞的移动预览不含 `previewHash`，执行移动需要它。

成员工作交接的 `previewMemberHandover` 和 `createMemberHandover` 只经业务网关，要求人类项目管理员身份。交接复用 `RecordBatch`（`action = "update"` 且 `handover = true`），进度、拒绝明细与取消沿用既有批量任务接口。

| 领域 | 操作 | 常规 | 特殊 | 业务网关 | 开放网关 |
| --- | ---: | ---: | ---: | ---: | ---: |
| identity | 133 | 124 | 9 | 120 | 12 |
| project | 115 | 115 | 0 | 115 | 2 |
| workitem | 132 | 128 | 4 | 131 | 47 |
| planning | 60 | 60 | 0 | 60 | 24 |
| insights | 86 | 85 | 1 | 86 | 24 |
| 总计 | 526 | 512 | 14 | 512 | 109 |

特殊操作仍有 HTTP 绑定。表单、模板、重定向、文件流和内容协商保留专用处理逻辑。

| 适配 | operationId |
| --- | --- |
| HTML | getAccountCenter、getAccountEnter、issueOrganizationSignInTicket |
| 303 | startOrganizationSignIn、startConnectionSignIn、completeConnectionSignIn |
| 表单 | completeOrganizationSignIn（303）、issueApplicationAccessToken（OAuth） |
| YAML | getOpenAPI |
| multipart | createRecordImport |
| 文件下载或导出 | downloadRecordImportTemplate、downloadRecordImportErrors、exportRecords、exportMetricChartCSV |

11 处开放对象使用 `map<string, google.protobuf.Value>`。它们包括错误详情、事件类型的 schema 与例子、订阅事件数据、空间与项目配置审计详情、定义发布变更前后快照、关联视图的可读值、记录历史事件数据和图表布局。其余具有约束的映射、嵌套数组和变体使用对应的具体类型。[序列化测试](../../internal/service/protohttp/json_test.go)覆盖示例、数字精度、空值、枚举与变体。
