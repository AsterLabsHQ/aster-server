# 独立服务与双网关

同一份 [HTTP 契约](../api/openapi.yaml) 支持两种运行方式。原有 `ones serve` 保留全部接口和 `ONES_WORKFLOW_JOBS` 开关。拆分部署时启动以下七个进程，另行启动所需的 worker。两种方式默认占用同一业务端口，切换时先停旧入口。

| 二进制 | 默认监听 | 职责 |
| --- | --- | --- |
| `business-gateway` | 127.0.0.1:8080 | 浏览器、账号中心、成员令牌和接口文档 |
| `openapi-gateway` | 127.0.0.1:8081 | 应用凭据交换和已授权的安装调用 |
| [identity](../cmd/identity) | 127.0.0.1:8101 | 租户、账号、会话、Agent、应用、订阅、OAuth、身份查询和接口文档 |
| [project](../cmd/project) | 127.0.0.1:8102 | 空间、项目、定义、模板、自动化规则和通知 |
| [workitem](../cmd/workitem) | 127.0.0.1:8103 | 工作项与查询、智能体工具、附件、评审、跨空间同步规则、导入导出 |
| [planning](../cmd/planning) | 127.0.0.1:8104 | 计划与排期、工时、节点任务、节假日和工作日历 |
| [insights](../cmd/insights) | 127.0.0.1:8105 | 搜索、视图、全景、甘特图查询和度量 |

## 本机启动

使用 PostgreSQL 17。先按[数据库初始化说明](../README.md#database-initialization)迁移并授权运行角色。按[配置样例](../configs/server.env.example)准备 `.env.local`，其中 `ONES_DATABASE_URL` 使用独立工作进程和单体入口的 `aster_runtime` 账号。单租户模式要求恰好一个组织，空库先用 `bin/ones create-tenant` 创建，详见[运行说明](../README.md)。

独立 HTTP 入口只接受本服务账号或回滚用的 `aster_runtime`。单体、CLI 和独立工作进程的全量自检只接受 `aster_runtime`、`ones_rt_*` 测试账号及迁移属主。入口与账号不符或服务账号未登记时返回 `RuntimeSchemaInsufficientPrivileges`。缺少状态视图时返回 `RuntimeSchemaMissing`。旧库缺少服务自检所需的 `role_grants_checksum` 列（SQLSTATE 42703）、基线或本账号摘要不匹配时返回 `RuntimeSchemaBehind`。基线一致时重新执行迁移和授权即可。

B2 的过渡授权列 `runtime_lock` 已纳入单一基线。B1b 为 `records` 补充该列后共 20 张表使用。旧库校验和不匹配，需要重建空库并重新初始化。使用 Compose 时，确认本项目的全部卷可丢弃后执行 `docker compose down -v` 和 `docker compose up -d --build`。切换共享账号只适用于同一基线。详见[重建说明](compose.md)。

五个服务各使用同一数据库、同一 schema 中的 `aster_<服务名>_runtime` 账号。在仅当前用户可读的 `.ones-db-local/` 目录中按服务名分别存放连接串。每个文件只写一行 URL，例如 `.ones-db-local/project` 只含 `aster_project_runtime` 的连接串。不要提交凭据。在仓库根目录运行以下 Bash 命令，按 Ctrl+C 结束本次启动的所有进程。

```bash
make build-services fetch-gateways
set -a
. ./.env.local
set +a
(
  export ONES_AUTH_TRUSTED_PROXY_CIDRS=127.0.0.1/32
  pids=()
  trap 'kill "${pids[@]}" 2>/dev/null || true; wait' EXIT
  trap 'exit' INT TERM
  port=18080
  for svc in identity project workitem planning insights; do
    [[ -s .ones-db-local/$svc ]] || exit 1
    ONES_ADMIN_ADDR="127.0.0.1:$port" ONES_DATABASE_URL="$(< ".ones-db-local/$svc")" "bin/$svc" & pids+=("$!")
    port=$((port + 1))
  done
  bin/ones run-workflow-jobs & pids+=("$!")
  for svc in business-gateway openapi-gateway; do
    env -u ONES_DATABASE_URL "bin/$svc" & pids+=("$!")
  done
  wait -n
)
```

临时回滚到单账号时，停机后让五个服务直接继承 `.env.local` 中的 `ONES_DATABASE_URL`。这会取消表级隔离。使用 Compose 时按[数据库账号与回滚](compose.md#数据库账号与回滚)切换挂载。

也可逐个执行 `go run -mod=readonly ./cmd/project` 等命令。无参数时默认执行 `serve`。单独构建镜像可执行 `docker build -f deploy/docker/backend.Dockerfile --build-arg ASTER_COMMAND=project -t aster-project:local .`，参数取上表任一二进制名，默认 `server` 保留原 CLI。容器内按需将相应监听地址改为 `0.0.0.0:端口`，取消 `ONES_PLAIN_HTTP=1`，配置实际可达的内网服务地址和外部 TLS 终止。

## 后端进程与排空

五个共享库后端的 `serve` 和 `worker` 均先启动独立管理端。它只接受回环 IP 与端口，默认 `ONES_ADMIN_ADDR=127.0.0.1:18080`，不注册到服务发现。同机多进程需分配不同端口。探针和排空命令使用与目标进程相同的地址，无需数据库配置。按上面的本机脚本，项目服务使用 18081。

| 命令 | 行为 |
| --- | --- |
| `probe live` | 进程存活即成功，停机排空期间仍可用 |
| `probe startup` | Kratos 启动和必要的注册完成后成功 |
| `probe ready` | 初始化完成、必要依赖可用且未排空时成功 |
| `drain` | 向管理端发送 `POST /drain`，立即撤就绪、停领，等待摘流窗口。重复请求共用同一窗口 |
| `worker` | 只启动本服务注册的队列、中继和消费者，不开业务端口。共享库五服务当前均未接管队列或中继 |
| `migrate` | 仅供独立库服务注册。五个共享库服务拒绝该命令，共享库仍由 `ones migrate` 迁移 |

例如 `ONES_ADMIN_ADDR=127.0.0.1:18081 bin/project probe ready`。三个探针对应管理端的 `GET /healthz/live`、`/healthz/startup`、`/healthz/ready`，返回 200 时退出 0，其他情况退出非零。业务端口保留 `/healthz`。

启动检查共用 `ONES_DB_CONNECT_TIMEOUT`（默认 30 秒），包括连库、Schema、文件存储和单租户查询。构建期间收到终止信号立即取消检查并停领，跳过摘流等待。API 就绪要求业务监听正常、数据库可用。`dynamic` 和 `k8s` 下，五个后端的 ready 都检查本进程的证书有效性，依赖远端身份服务的四个后端还要求身份连接池非空。任一条件不满足或开始排空时，ready 返回 503。live 不检查证书。

`drain` 不终止主进程。preStop 与 SIGTERM、SIGINT、SIGQUIT 共用一次摘流窗口，终止宽限从 preStop 开始计算。摘流后只注销一次，再停止业务服务。终止信号中断注册时，只有注册器直接返回本次中断引起的 `context.Canceled` 才按正常取消处理。注册失败也要等待已启动的 HTTP 和 gRPC 服务退出。管理端在等待结束后才关闭，仍在等待摘流的 `POST /drain` 会收到 503。随后依次执行 Wire 清理和遥测刷新。超时仍有在途工作时跳过 Wire 清理并非零退出，未结算的任务按各自租约恢复。

```text
APIShutdown    = max(15s, ONES_HTTP_TIMEOUT + 5s)
WorkerShutdown = max(ONES_WORKER_SHUTDOWN_TIMEOUT, 最长有效尝试时间 + 4s)
TerminationGrace >= DrainWait + DeregisterTimeout + ShutdownTimeout + 3s + 4s + 5s + 3s
```

`ONES_DRAIN_WAIT` 默认 API 10 秒、Worker 0 秒。注销为 `dynamic` 模式的 API 预留 10 秒，`static`、`k8s` 模式的 API 和 Worker 为 0 秒。Kratos 只使用对应的业务停止预算 `ShutdownTimeout`。最后四项依次为管理端关闭、Wire 清理、OTel 刷新和安全余量。默认动态 API 至少需要 50 秒，常规新 Worker 至少需要 39 秒。Compose 通用宽限为 60 秒。调大处理时限或摘流窗口时需同步调整部署宽限。

### 队列交接

五个共享库服务的 Worker 当前均为空，全部队列仍由旧 `ones` 处理。旧中继和[事件积压采集](arch/background-jobs.md#积压采集与告警)留在 `ones relay-events`，五服务不接管旧中继更新权限。

交接前先在旧进程和目标 Worker 核对 [`backlog_database` 与聚合规则](arch/background-jobs.md#同库去重与跨库汇总)。同库使用相同的 `ONES_OTEL_BACKLOG_DATABASE`，默认均为 `shared`。新旧 `job` 不同也按库去重。按部署清单为每个预期库和启用队列配置[缺样告警](arch/background-jobs.md#缺样告警与无标签回退)。任一组合缺样时，跨库总量不完整，不能据此解除告警或缩容。交接期间仍须保证执行和采集各有唯一归属。

1. 按[边界清单](arch/service-boundaries.yaml)核对调度方和任务类型。受共享装配影响的服务先完成 B1b 拆分。完成下列适配器改造后，为目标 Worker 登记任务和积压查询。全量入口 `backlog.Observe` 仅供旧 `ones` 使用。独立服务给 `queues.Observe` 只传本服务的读取函数，例如项目服务传 `queues.Project`。通过 `cmd/archmap` 复核最小读写权限，按角色原子切换授权，验证认领、续租、结算和只读采集。
2. 在所有旧副本设置 `ONES_WORKER_DISABLED_QUEUES=record_import,workflow_upgrade` 并重启，内联部署包括 `ones serve`。确认旧任务停止认领、在途任务排空，对应查询及全库和租户样本均已停止，再启新进程。
3. 分别启动 `workitem worker --only=record_import` 和 `project worker --only=workflow_upgrade`，核对新服务的积压与执行指标。以上仅示例交接后的命令。启动时先校验全部已装配队列，未知、重复或归属其他服务的队列均会导致启动失败。默认运行全部已注册队列，`--only` 优先于 `ONES_WORKER_QUEUES`，选择未注册的队列也会导致启动失败。
4. 回退到带库标签的版本时保持原别名。若旧镜像无库标签，先恢复能覆盖目标库新旧样本的单库告警、缺样和扩缩容规则，确认生效后暂停受影响的跨库告警，再回退镜像。先停新 Worker，确认任务排空、采集停止和旧账号权限可用，逐队列从禁用列表移除并重启旧进程。核对旧端新样本，自动化另按[告警切换顺序](arch/background-jobs.md#自动化告警切换)操作。

新 Worker 默认最多打开 8 个数据库连接、保留 4 个空闲连接，可通过 `ONES_DB_MAX_OPEN_CONNS` 和 `ONES_DB_MAX_IDLE_CONNS` 调整。以下适配器交接前必须完成改造并验证排空行为。

- `eventbus.RunRelay` 须分离领取与在途上下文，停领后继续完成发布和确认。
- `media_cleanup` 须在批次内每次独立领取前检查停领状态，排空后不再领取后到任务。
- `file_verify` 须分开任务外层上限和停机结算基准，避免把 168 小时上传期限用作停机等待时间。

### 自动化迁入 project 前的验收条件

`backlog.Automation` 暂只供旧 `ones run-automation` 使用。六条队列仍归 `automation`，调度候选还会读取开放平台授权和工作项记录，详见[跨服务读表清单](arch/service-coupling.yaml)。迁入 `project` 前须逐项验收。

1. 明确六条队列的调度归属与授权，更新边界清单。将跨域读取改为由所属服务提供数据，核对项目服务角色的最小权限。
2. 从实际装配的 Worker 验证读取函数及完整仓内依赖，断言 SQL 只读且可达表集精确等于核准的本域表与共享基础设施表，禁用队列不再查询其专属表。
3. 用目标角色验证六队列全开时的查询次数和代表性数据量下的两秒采集预算，核对退避、阻塞计龄，演练双向停领、排空、停采、接管及缺样告警。

## 路由与凭据

- 两个网关按[路由声明](../internal/server/authorization_http_routes.go)中的方法、路径模板、凭据和服务归属匹配。缺少声明的路径、越界操作和受限路径与动态参数冲突时返回 404。跨网关使用凭据访问共享操作返回 401。各服务保留原有资源授权、应用 scope、项目授权、会话 CSRF、Agent 令牌只读限制和幂等性检查。
- 业务网关保留账号、登录、应用与安装管理等成员操作。匿名 `GET /open/v1/openapi.yaml` 下载的是完整接口说明。开放网关仅转发 `POST /oauth/token` 和[权限目录](../api/permissions.md)中声明安装令牌及应用 scope 选项的操作，包括允许空 scope 的 `GET /open/v1/me` 和 `GET /open/v1/event-types`。交换使用 HTTP Basic 和表单，后续调用使用 `Bearer ones_app_…`。开放网关剥离 Cookie。相同路径可因方法或凭据而分流，例如应用可读 `GET /open/v1/projects`，创建项目仍由成员执行。
- Agent Runtime 和 Agent Run 专用凭据操作仅在身份服务的独立受控入口或原 `ones serve` 可用。运行中的智能体改工作项用的 `POST /open/v1/agent-runtime/v1/mcp` 属于工作项服务，受控入口须把这个路径转到工作项服务。按原约定提供组织 Host、HTTPS、专用令牌和可信 TLS 终止。两侧网关均不转发这些控制操作。不要把后端监听端口直接发布到公网。
- 成员的 AI 助手通过业务网关的 `POST /open/v1/mcp` 使用[工作项工具](../internal/service/agenttools/tools.go)，凭据是成员令牌，权限与本人相同。两个工具入口都用 Model Context Protocol，每个请求独立，不建会话。
- 每个后端的 `GET /healthz` 检查自身数据库连接。两个网关的同名探针检查到身份服务的链路，其他后端需各自探测。上游连接失败返回 502，超时返回 504。已发送响应头的流中断时关闭连接。业务接口自行返回的状态、错误体、响应头和流式内容直接转发。

## 服务调用与配置

每个入口都由本目录的 `wire.go` 和生成的 `wire_gen.go` 组装，例如[项目服务](../cmd/project/wire.go)。两个网关由 [aster-gateway](https://github.com/AsterLabsHQ/aster-gateway) 的独立 kratos 模块维护。网关无需数据库、对象存储、消息代理或签名密钥。五个服务分别使用连接池，共用已迁移的 PostgreSQL，规划连接预算时计入每个实例的 `ONES_DB_MAX_OPEN_CONNS` 和后台任务。

项目、工作项、计划、洞察服务先解析租户 Host，再携带选中的会话或 Bearer 调用身份服务。每次请求重新认证，身份服务不可用时拒绝执行。安装令牌摘要由原凭据重建，资源域仍校验实时授权。账号对节假日的写权限在计划事务内验证。涉及[同步跨域写入](arch/command-consistency.md)的用例继续在本地事务内调用领域协作者，保留审计和发件箱原子性。

- 静态模式通过 `ONES_<角色>_ADDR` 和 `ONES_<角色>_URL` 分别设置监听地址和目标源站。角色大写，连字符换成下划线。业务网关未单独配置时继承 `ONES_HTTP_ADDR`。内网 URL 只允许 HTTP 或 HTTPS 的协议与主机端口，跨机器传输凭据时使用受保护的网络和 TLS。网关默认超时为 `ONES_HTTP_TIMEOUT` 加 5 秒，可用 `ONES_GATEWAY_TIMEOUT` 指定。
- 外层入口须保留浏览器或应用原始 Host。单租户模式对两侧使用相同的 `ONES_PRIMARY_DOMAIN`，包含已配置的端口。子域模式使用同一组织或账号域名。生产环境按调用方入口区分网关并保留该 Host。只在网关上用 `ONES_GATEWAY_TRUSTED_PROXY_CIDRS` 信任实际 TLS 终止节点，要求它覆盖转发头。在后端用 `ONES_AUTH_TRUSTED_PROXY_CIDRS` 指定网关及可信代理链的来源，确保限流使用正确客户端 IP。可信服务间调用可沿用网关生成的请求 ID。两处默认均不信任任何来源。
- 所有拆分入口都不启动内嵌作业。部署一份独立的 `ones run-workflow-jobs`，按需保留 `run-automation`、`deliver-events`、文件、媒体、Kafka 等[现有工作进程](arch/background-jobs.md)。如迁移期间仍运行旧 HTTP 入口，将旧入口设为 `ONES_WORKFLOW_JOBS=external`。

### 组织单点登录

组织所有者可接入自己的 OpenID Connect 登录服务。身份服务和 `ones serve` 使用同一套[登录客户端](../internal/data/identity/oidc.go)配置。`ones deliver-events` 也读取身份密钥，用于[邮件投递](#邮件)。

| 环境变量 | 说明 |
|---|---|
| `ONES_IDENTITY_KEY` | Base64 编码的 32 字节密钥，用于加密登录服务的客户端密钥和待发身份邮件。所有身份副本使用同一个值。未配置时，接入登录服务、请求验证码和创建邀请等操作返回 409 `identity_key_not_configured` |
| `ONES_SSO_PRIVATE_CIDRS` | 仅身份服务和 `ones serve` 读取。用逗号分隔允许登录服务所在的私有网段。默认只能访问公网地址 |

- 请将密钥与数据库备份分开保管。更换或丢失后，已保存的客户端密钥无法解密，须由各组织重新填写。
- 在登录服务中登记的回调地址为 `<组织源站>/open/v1/auth/connections/<连接 ID>/callback`。
- 身份服务须能通过 HTTPS 访问登录服务，并信任其证书。请求不跟随重定向，10 秒超时。

### 邮件

只有 `ones deliver-events` 读取以下配置，使用 [SMTP 客户端](../pkg/smtpmail/client.go)发送验证码、组织邀请、应急登录通知和成员通知。身份服务只保存加密后的待发身份邮件，不连接邮件服务器。

| 环境变量 | 说明 |
|---|---|
| `ONES_SMTP_ADDR` | 邮件服务器的主机和端口。停用邮件时将本表四项全部留空 |
| `ONES_SMTP_USER`、`ONES_SMTP_PASSWORD` | 可选的登录凭据，须同时设置或同时留空 |
| `ONES_MAIL_FROM` | 配置 SMTP 时必填的发件地址 |

设置 `ONES_SMTP_ADDR` 时，`deliver-events` 还需要与身份服务相同的 `ONES_IDENTITY_KEY`，用于解密待发身份邮件。缺少密钥时[配置校验](../internal/conf/config.go)失败，整个投递进程无法启动。两条邮件队列的启停和结算见[后台任务](arch/background-jobs.md#后台任务运行契约)。

### Kafka 连接

`ones relay-events`、`ones project-events` 和 `ones inspect-event-pipeline` 使用[同一套连接配置](../internal/data/kafkaevents/config.go)，由 `ONES_KAFKA_TOPIC` 指定版本一主题。

`ones relay-messages` 沿用上述连接配置，忽略 `ONES_KAFKA_TOPIC`。它以 `aster_relay_v2_runtime` 连接共享库，只领取 `event_relay_queue_v2`，按每条消息的目的地选取主题。主题不存在时该消息退避重试，其他流继续发送。目前默认部署未启动此命令。

| 环境变量 | 说明 |
|---|---|
| `ONES_KAFKA_TLS` | `1` 表示用 TLS 1.2 以上连接 |
| `ONES_KAFKA_CA` | 验证 Broker 的 CA 文件。不设时用系统信任的 CA |
| `ONES_KAFKA_CERT`、`ONES_KAFKA_KEY` | 客户端证书和私钥文件，须同时设置 |

三个文件都是 PEM 格式。启动时先检查一遍，之后每次建立连接都重新读取，更换证书不用重启进程。已建立的连接继续使用旧证书，直到断开。客户端证书和 Broker 证书可以由不同的 CA 签发，例如 Strimzi 的 clients CA 和 cluster CA。

### 后端发现模式

`ONES_DISCOVERY_MODE` 默认是 `static`。上面的本机脚本使用各服务的静态 HTTP 源站，身份校验仍走 `GET /open/v1/me`。此模式不开 gRPC 端口。旧版 `ones serve`、迁移和 worker 忽略拆分服务的发现配置。

设为 `dynamic` 或 `k8s` 时，后端忽略 `ONES_<角色>_URL`。身份以外的四个服务每次验证成员或安装凭据时，通过 [Identity.Authenticate](https://github.com/AsterLabsHQ/aster-proto/blob/1910d5649a99df325e4bd0e577c587607400c1f6/business/support/identity/v1/identity.proto) 直接连接身份服务，传递原始 Host 和唯一选中的凭据。身份服务独立校验 Host、会话或令牌、成员状态或安装身份。RPC 最长 3 秒，受原请求更短的截止时间或取消信号约束。

两种模式的身份 RPC 都强制双向 TLS，客户端校验服务名 `aster.identity`。身份 RPC 默认监听 `127.0.0.1:9101`，通过 `ONES_IDENTITY_GRPC_ADDR` 调整。五个后端的业务端口在 `k8s` 下使用双向 TLS 的 HTTPS，在 `static` 和 `dynamic` 下仍使用明文 HTTP。

滚动升级时，先升级全部 `identity` 副本，再升级四个调用方。回退时先回退调用方，再回退 `identity`。旧版身份服务返回的业务错误 `Unavailable` 不带 `identity.aster` 域的 `ErrorInfo`，新客户端会将其误判为传输失败。

调用方在后台维护连接池，每次 RPC 轮询一次，跳过处于 `TransientFailure` 的连接（全部如此时仍按顺序选取），不在另一副本重放失败请求。摘除地址后立即停止新调用，等在途请求结束再关闭连接。

- 首次同步前或快照确认没有可用地址时，立即停发，依赖身份 RPC 的请求返回 502。
- 仅当本次 3 秒调用和原请求都未取消、未到截止时间，RPC 返回的 `Unavailable` 又不带 `identity.aster` 域的 `ErrorInfo` 时，才判为传输失败。`DeadlineExceeded` 一律不触发隔离。
- 发现服务断连时保留上次快照。传输失败的地址隔离 30 秒。若只剩一个可用目标，保留该目标，本次请求仍返回错误。增量更新摘除最后一个健康副本时，快照内被隔离的地址立即恢复，不会因隔离而停发。隔离到期后仅在快照仍有效且地址仍在时恢复。完整同步会清除全部隔离标记。地址从所有切片消失后再就绪，也可立即恢复。
- 距最近一次成功完整同步满 10 分钟后停发，并记录 `discovery snapshot expired` 告警。增量更新不能续期，须重新完整同步到可用地址后才恢复。运行中不切换发现模式。

### 后端证书热加载与换根

`static` 不加载证书。`dynamic` 和 `k8s` 的每个后端 API 进程通过 `ONES_RPC_CA`、`ONES_RPC_CERT`、`ONES_RPC_KEY` 分别指定 CA 包、叶证及中间证书链、私钥的 PEM 文件。生产环境按工作负载分别提供私钥，并确保挂载路径可见文件更新。

- `dynamic` 下，identity 的证书需要 `serverAuth` 和 DNS SAN `aster.identity`，其余四个后端需要 `clientAuth`。不要求 URI SAN。
- `k8s` 下，五个后端的证书都须同时具备 `serverAuth` 和 `clientAuth`，且恰好有一个 SPIFFE URI SAN，格式为 `spiffe://<信任域>/ns/<命名空间>/sa/<服务账号>`，服务账号须与本进程的角色同名。identity 须同时包含 `aster.identity` 和实际 Service DNS 两个 DNS SAN，其余后端各自包含实际 Service DNS。

每个进程共用一个[身份加载器](../pkg/tlsidentity)，每 30 秒按文件内容哈希检测变化。加载器检查证钥匹配、叶证有效期、证书链、所需用途、URI SAN 和 DNS SAN。identity 的证书缺少 `aster.identity` 时不予加载，否则调用方重连时会验名失败。`k8s` 下所有后端的证书至少要有一个 DNS SAN。CA 包至少含一张证书，每张都须可解析且为 CA。全部通过后才原子替换快照。首次加载失败会阻止启动。运行中加载失败只记录原因类别，继续使用仍有效的快照。有效期取叶证与中间证书、根证书中最早的到期时间（存在多条可用链时取最晚的一条）。到期且没有有效替代时，进程撤销就绪、拒绝新握手并主动关闭已跟踪的 mTLS 连接，禁止回退到明文。系统时钟回拨时，到期定时器按当前时钟重新安排。

gRPC 和 HTTPS 均要求 TLS 1.3 或更高版本，服务端关闭会话票据。正常换证和更新根包只影响新握手。identity 的 gRPC 服务端将 `MaxConnectionAge` 设为 20 分钟（约 ±10% 抖动），发送 GOAWAY 后给在途调用留出 30 秒宽限（`MaxConnectionAgeGrace`）。HTTPS 连接寿命由调用方控制。

| 指标 | 观察内容 |
| --- | --- |
| `ones.tls.connections.active` | 按 `direction`（server/client）、`transport`（grpc/https）、`local_root`（本端链根指纹；有多条可用链时取到期最晚的一条）和 `peer_root`（对端链根指纹）统计活跃连接数 |
| `ones.tls.handshakes` | 按与活跃连接相同的四个属性累计成功握手次数，用于发现两次采集之间开关的短连接 |
| `ones.tls.certificate.expires_in` | 当前身份剩余有效秒数，取证书链中最早的到期时间 |
| `ones.tls.roots.loaded` | 每个已加载的 `root_fingerprint` 对应一个值为 1 的序列 |
| `ones.tls.reloads` | 按 `outcome`（ok/failed）统计加载次数，失败时用 `reason` 区分 read、parse、mismatch、expired、usage、chain、san |

根指纹为证书 DER 的 SHA-256 全长小写十六进制值。先下发新旧双根，核对所有实例的已加载指纹和叶证余期，再切换签发方并重签叶证。至少观察一个最大连接寿命（含抖动）及排空宽限。**以所有后端中 `local_root` 或 `peer_root` 为旧根的序列同时满足两点为准：`ones.tls.connections.active` 归零，且 `ones.tls.handshakes` 不再增长**，确认回滚也不再依赖旧根后再撤旧根。

### 调用方白名单

`k8s` 模式下，[callers.go](../internal/server/callers.go) 按对端证书的 SPIFFE URI SAN 识别调用方，默认拒绝。信任域和命名空间取自本进程自己的证书，无需另外配置，因此五个后端和两个网关须部署在同一命名空间。`static` 和 `dynamic` 的证书不含服务账号，不做这项检查。

| 入口 | 允许的服务账号 |
| --- | --- |
| `Identity.Authenticate` | `project`、`workitem`、`planning`、`insights` |
| 各后端 HTTPS 路由 | `business-gateway` 或 `openapi-gateway`，范围与[生成的网关路由](../internal/server/gateway_catalog.go)相同 |
| `GET /healthz` | 两个网关 |

- Worker 使用单独的服务账号（如 `project-worker`），不继承同名 API 的权限。
- 新增 RPC 时在 `rpcCallers` 登记调用方，漏登记或多登记时测试失败。HTTP 路由不另设清单。
- 智能体运行时和 Run 凭据的路由尚未经网关转发，`k8s` 模式下均被拒绝。
- 被拒的 RPC 返回 `PermissionDenied`。调用方按部署错误处理，对用户返回 502，不返回 401，也不隔离副本。被拒的 HTTPS 请求返回 403 `caller_not_allowed`。本端身份过期时，RPC 返回 `Unavailable`，HTTPS 返回 503。
- 排查时在被调方日志中搜索 `backend caller denied`，`caller` 为对端 URI SAN，`target` 为 RPC 全名或路由。

### Kubernetes 发现

[Helm Chart](kubernetes.md) 按以下要求部署后端。`ONES_DISCOVERY_MODE=k8s` 用于验证发现和后端 mTLS。生产切流须等后端与网关完成 mTLS 联验。五个后端都不连接 Nacos，身份服务在独立于 HTTPS 的端口启动 gRPC 监听。

1. 在目标命名空间（示例为 `aster`）创建名为 `identity` 的 Service，选择身份服务 Pod，TCP 端口命名为 `grpcs`。将 `targetPort` 指向 Pod 可达的 RPC 监听端口，例如 `ONES_IDENTITY_GRPC_ADDR=0.0.0.0:9101` 对应 `targetPort: 9101`。保留默认的 `publishNotReadyAddresses: false`。
2. 按 [Chart 中的角色](../deploy/helm/aster-server/templates/services.yaml)为各 API Pod 设置同名的 `spec.serviceAccountName`。仅 project、workitem、planning、insights 需要目标命名空间内 EndpointSlice 的 `list` 和 `watch` 权限。identity、Worker 和网关无需此权限。各进程须与 `identity` 同处一个命名空间，否则会被[调用方白名单](#调用方白名单)拒绝。
3. 四个调用方设置 `ONES_DISCOVERY_NAMESPACE=aster`，使用集群内 ServiceAccount 凭据按 `kubernetes.io/service-name=identity` 过滤 [EndpointSlice](https://kubernetes.io/docs/concepts/services-networking/endpoint-slices/)。标签仅筛选结果，[RBAC](https://kubernetes.io/docs/reference/access-authn-authz/rbac/) 允许读取该命名空间内的所有切片。
4. 在身份服务容器的 `readinessProbe.exec` 中调用 `identity probe ready`，使 EndpointSlice 的 `ready` 条件反映业务监听和排空状态。使用[本仓镜像](../deploy/docker/backend.Dockerfile)并指定 `ASTER_COMMAND=identity` 时，二进制安装为 `ones`，对应的 `command` 为 `["/usr/local/bin/ones", "probe", "ready"]`。

调用方合并各切片的 IPv4 和 IPv6 地址，按地址与端口去重，直接拨号到 Pod。只接收 `ready` 明确为真且 `terminating` 未设置或为假的端点。

LIST、WATCH 建流和流内错误记录为 `EndpointSlice watch failed` 告警，只带 HTTP 状态码或原因：`unknown`、`watch_closed`（流自行关闭且没有事件）、`no_list`（整个轮换周期既没有成功的 LIST，也没有报过 LIST 失败，例如被限流后一直等待 `Retry-After`）。LIST、建流和流内错误分别去重，连续相同的错误只记录一次，成功或换成别的错误后会再次记录。去重状态在每个 3–4 分钟的轮换周期开始时复位，所以持续的同类故障每个周期最多记录一次。告警字段 `target_service` 是被发现的服务名，进程日志自带的 `service` 字段不变。

### Nacos 发现

设为 `dynamic` 时，七个进程使用同一个 Nacos 注册中心，忽略静态服务源站。两个网关按原有契约验证并选择归属，再从后台订阅维护的本地列表轮询可用 HTTP 实例。网关不注册自身，也无需 RPC 证书。服务间 HTTP 和注册中心在受保护的私有网络通信。

| 进程 | 注册的服务名 | 对外提供的内网协议 | 订阅 |
| --- | --- | --- | --- |
| identity | `aster.identity` | HTTP、gRPC over TLS | 无 |
| project | `aster.project` | HTTP | 身份 gRPC |
| workitem | `aster.workitem` | HTTP | 身份 gRPC |
| planning | `aster.planning` | HTTP | 身份 gRPC |
| insights | `aster.insights` | HTTP | 身份 gRPC |
| 两个网关 | 无 | 外部 HTTP，生产环境在入口终止 TLS | 本侧路由涉及的服务 HTTP |

在本仓根目录执行 `docker compose up -d --build` 即可启动[完整后端](compose.md)，自动准备注册中心、凭据和证书。若已有私有注册中心，也可以在本仓使用以下命令。先按本机启动说明导出数据库、Host 和可信代理配置。用私有环境文件提供 `ONES_DISCOVERY_ADDR`（主机和端口）、`ONES_DISCOVERY_NAMESPACE`（专用命名空间 ID）、`ONES_DISCOVERY_USERNAME` 和 `ONES_DISCOVERY_PASSWORD`。可选的 `ONES_DISCOVERY_GROUP` 和 `ONES_DISCOVERY_CLUSTER` 在所有进程中须一致。详见[配置样例](../configs/server.env.example)。

```bash
make build-services fetch-gateways
export ONES_DISCOVERY_MODE=dynamic
# 在不同终端启动，证书目录由部署环境提供
ONES_DATABASE_URL="$(< .ones-db-local/identity)" \
ONES_RPC_CA=/run/aster/ca.pem ONES_RPC_CERT=/run/aster/identity.pem \
  ONES_RPC_KEY=/run/aster/identity.key bin/identity
# 在各自的终端把 svc 依次设为 project、workitem、planning、insights
svc=project
ONES_DATABASE_URL="$(< ".ones-db-local/$svc")" \
ONES_RPC_CA=/run/aster/ca.pem ONES_RPC_CERT=/run/aster/resource.pem \
  ONES_RPC_KEY=/run/aster/resource.key "bin/$svc"
env -u ONES_DATABASE_URL bin/business-gateway
env -u ONES_DATABASE_URL bin/openapi-gateway
```

- 数据库、结构与租户启动检查通过后，Kratos 绑定监听端口并用每个进程的实例 ID 注册。单网卡容器可用 `0.0.0.0:端口` 监听，Kratos 选择实际网卡地址。多网卡时显式绑定调用方可达的内网 IP。拒绝把通配地址和零端口注册为目的地。同一主机上的副本须区分端口，identity 还需区分 RPC 端口。
- 发现有传播延迟，崩溃与更新之间的请求可能遇到连接失败。重连后由 SDK 重注册与恢复订阅。若进程启动注册失败，排查网络、权限和证书后重新启动。
- 正常退出先注销临时实例，再由 Kratos 排空请求，Wire 停止订阅并释放客户端和数据库资源。注册中心离线时注销失败会记录告警，进程继续排空并关闭临时会话。崩溃由注册中心按临时实例连接状态摘除。运行中的数据库故障请另用各后端 `/healthz` 探测，部署平台应停止不就绪的实例。

## 生成与检查

五个领域直接导入锁定的 aster-proto Go 模块。[契约导入与检查](arch/proto-contracts.md)说明如何运行 `make check-proto` 并用 `make check-openapi` 复验同版投影。原有 `ones serve` 和独立服务共用生成的 HTTP 处理函数及同一套授权策略。身份服务仅在 `dynamic` 和 `k8s` 模式下提供内部 gRPC 接口。

`make wire` 重新生成 `cmd/...` 内全部注入器，覆盖上述五个领域入口、原 [server](../cmd/server/wire.go)、[archmap](../cmd/archmap/wire.go)、[permission-docs](../cmd/permission-docs/wire.go) 和 CLI 共用库。运行 `make check-wire` 验证生成结果。修改路由归属或权限后运行 `go generate ./internal/server` 同步生成[权限目录](../api/permissions.md)，另按下文更新网关路由。`make check-contracts` 会逐项核对路由归属、凭据边界及生成文件。提交时保留生成文件。

## 验证

默认示例的公开 Host 为 `127.0.0.1:8080`。下列检查不需要真实密钥。

```bash
curl -fsS http://127.0.0.1:8080/open/v1/auth/methods
curl -i -H 'Host: 127.0.0.1:8080' -d 'grant_type=client_credentials' http://127.0.0.1:8081/oauth/token
curl -i http://127.0.0.1:8081/open/v1/auth/session
curl -i -X POST http://127.0.0.1:8080/oauth/token
make check-contracts
go test -race -mod=readonly ./internal/infra/discovery -run 'Test(Discovery|Pool|Watcher|Registry|Kubernetes|EndpointSlice|Nacos)'
go test -race -mod=readonly ./internal/conf -run 'Test(Backend|Gateway|Discovery)'
go test -race -mod=readonly ./internal/server -run 'Test(Backend|Gateway|IdentityRPC|IdentityClient|Discovery)'
go test -mod=readonly ./internal/conf -run '^TestMailAndIdentityKeyDeliverEventsConfig$'
go test -mod=readonly ./internal/data/identity -run '^TestOIDCClient'
go test -mod=readonly ./pkg/smtpmail ./internal/service/agenttools
```

预期依次为 200、401（缺少 Basic 凭据）、404、404。使用安装密钥成功换取令牌后，可在同一 Host 上通过开放网关请求 `GET /open/v1/me` 核验安装身份。

## 网关版本更新

两个网关以 Kratos v2.9.1 运行官方 Gateway 代理，五个服务保留 Kratos v3。主仓只生成授权投影。服务与网关各自在单独的 Go 模块校验依赖和 Wire，避免同一进程加载两套错误描述符。

- [网关锁](../deploy/docker/gateway.lock)依次记录公开完整提交与归档 SHA-256。[获取脚本](../deploy/docker/gateway-source.sh)校验下载内容、契约版本、网关清单和[本地授权摘要](../api/gateway.sha256)。构建只依赖公开归档与模块。来源无法访问或校验失败时停止，不能回退到浮动分支。请保持已引用的提交长期可访问。
- `make build-services` 生成本仓 CLI 及五个服务。`make fetch-gateways` 和 `make check-gateways` 分别在临时目录构建独立模块和运行其门禁。需 POSIX shell、tar、sha256sum、curl 或 wget。Compose 使用相同脚本和[单独的 Dockerfile](../deploy/docker/gateway.Dockerfile)，本机无需安装这些工具。
- 维护者先更新契约版本与授权策略。在授权变更时先将 `go run ./cmd/permission-docs -gateway-out "$TMP/routes_gen.go" -out "$TMP/permissions.md"` 输出到新建的私有临时目录，核对每条新增、移除及阴影路由。用获批内容的 SHA-256 更新 api/gateway.sha256，运行 `make check-contracts`。网关仓用 kratos/tools/sync.sh 导入获批的公开授权提交，校验再提交。不要把私仓工作树、配置或密钥打入公开归档。
- 选择公开网关提交后按以下步骤更新。先对照已审查的 Git 树核对解压内容，再写锁。回滚时以原提交重新锁定或整体恢复上一个兼容变更，包含授权摘要、策略和对应契约版本。重新构建并验证两个探针。

```sh
archive=$(mktemp)
curl -fsSL "https://codeload.github.com/AsterLabsHQ/aster-gateway/tar.gz/$PUBLIC_SHA" -o "$archive"
tar -tzf "$archive"
# 核对归档内容后执行
printf '%s %s\n' "$PUBLIC_SHA" "$(sha256sum "$archive" | cut -d ' ' -f1)" > deploy/docker/gateway.lock
rm "$archive"
make check-proto check-contracts check-gateways
docker compose up -d --build business-gateway openapi-gateway
```
