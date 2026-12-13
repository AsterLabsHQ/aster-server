# 独立服务与双网关

同一份 [HTTP 契约](../api/openapi.yaml) 支持两种运行方式。原有 `ones serve` 保留全部接口和 `ONES_WORKFLOW_JOBS` 开关。拆分部署时启动以下七个进程，另行启动所需的 worker。两种方式默认占用同一业务端口，切换时先停旧入口。

| 二进制 | 默认监听 | 职责 |
| --- | --- | --- |
| [business-gateway](../cmd/business-gateway) | 127.0.0.1:8080 | 浏览器、账号中心、成员令牌和接口文档 |
| [openapi-gateway](../cmd/openapi-gateway) | 127.0.0.1:8081 | 应用凭据交换和已授权的安装调用 |
| [identity](../cmd/identity) | 127.0.0.1:8101 | 租户、账号、会话、Agent、应用、订阅、OAuth、身份查询和接口文档 |
| [project](../cmd/project) | 127.0.0.1:8102 | 空间、项目、定义、模板、自动化规则和通知 |
| [workitem](../cmd/workitem) | 127.0.0.1:8103 | 工作项与查询、附件、评审、跨空间同步规则、导入导出 |
| [planning](../cmd/planning) | 127.0.0.1:8104 | 计划与排期、工时、节点任务、节假日和工作日历 |
| [insights](../cmd/insights) | 127.0.0.1:8105 | 搜索、视图、全景、甘特图查询和度量 |

## 本机启动

使用 PostgreSQL 17。先按[数据库初始化说明](../README.md#database-initialization)迁移并授权运行角色。按[配置样例](../configs/server.env.example)准备 `.env.local`，填写运行角色的 `ONES_DATABASE_URL`。单租户模式要求恰好一个组织，空库先用 `bin/ones create-tenant` 创建，详见[运行说明](../README.md)。在仓库根目录运行以下 Bash 命令，按 Ctrl+C 结束本次启动的所有进程。

```bash
make build-services
set -a
. ./.env.local
set +a
(
  export ONES_AUTH_TRUSTED_PROXY_CIDRS=127.0.0.1/32
  pids=()
  trap 'kill "${pids[@]}" 2>/dev/null || true; wait' EXIT
  trap 'exit' INT TERM
  for svc in identity project workitem planning insights; do
    "bin/$svc" & pids+=("$!")
  done
  bin/ones run-workflow-jobs & pids+=("$!")
  for svc in business-gateway openapi-gateway; do
    env -u ONES_DATABASE_URL "bin/$svc" & pids+=("$!")
  done
  wait -n
)
```

也可逐个执行 `go run -mod=readonly ./cmd/project` 等命令。新入口只接受无参数或 `serve`。单独构建镜像可执行 `docker build -f deploy/docker/backend.Dockerfile --build-arg ASTER_COMMAND=project -t aster-project:local .`，参数取上表任一二进制名，默认 `server` 保留原 CLI。容器内按需将相应监听地址改为 `0.0.0.0:端口`，取消 `ONES_PLAIN_HTTP=1`，配置实际可达的内网服务地址和外部 TLS 终止。

## 路由与凭据

- 两个网关按[路由声明](../internal/server/authorization_http_routes.go)中的方法、路径模板、凭据和服务归属匹配。缺少声明的路径、越界操作和受限路径与动态参数冲突时返回 404。跨网关使用凭据访问共享操作返回 401。各服务保留原有资源授权、应用 scope、项目授权、会话 CSRF、Agent 令牌只读限制和幂等性检查。
- 业务网关保留账号、登录、应用与安装管理等成员操作。匿名 `GET /open/v1/openapi.yaml` 下载的是完整接口说明。开放网关仅转发 `POST /oauth/token` 和[权限目录](../api/permissions.md)中声明安装令牌及应用 scope 选项的操作，包括允许空 scope 的 `GET /open/v1/me` 和 `GET /open/v1/event-types`。交换使用 HTTP Basic 和表单，后续调用使用 `Bearer ones_app_…`。开放网关剥离 Cookie。相同路径可因方法或凭据而分流，例如应用可读 `GET /open/v1/projects`，创建项目仍由成员执行。
- Agent Runtime 和 Agent Run 专用凭据操作仅在身份服务的独立受控入口或原 `ones serve` 可用。按原约定提供组织 Host、HTTPS、专用令牌和可信 TLS 终止。两侧网关均不转发这些控制操作。不要把后端监听端口直接发布到公网。
- 每个后端的 `GET /healthz` 检查自身数据库连接。两个网关的同名探针检查到身份服务的链路，其他后端需各自探测。上游连接失败返回 502，超时返回 504。已发送响应头的流中断时关闭连接。业务接口自行返回的状态、错误体、响应头和流式内容直接转发。

## 服务调用与配置

每个入口都由本目录的 `wire.go` 和生成的 `wire_gen.go` 组装，例如[项目服务](../cmd/project/wire.go)、[业务网关](../cmd/business-gateway/wire.go)和[开放网关](../cmd/openapi-gateway/wire.go)。网关无需数据库、对象存储、消息代理或签名密钥。五个服务分别使用连接池，共用已迁移的 PostgreSQL，规划连接预算时计入每个实例的 `ONES_DB_MAX_OPEN_CONNS` 和后台任务。

项目、工作项、计划、洞察服务先解析租户 Host，再携带选中的会话或 Bearer 调用身份服务 `GET /open/v1/me`。每次请求重新认证，身份服务不可用时拒绝执行。安装令牌摘要由原凭据重建，资源域仍校验实时授权。账号对节假日的写权限在计划事务内验证。涉及[同步跨域写入](arch/command-consistency.md)的用例继续在本地事务内调用领域协作者，保留审计和发件箱原子性。

- 通过 `ONES_<角色>_ADDR` 和 `ONES_<角色>_URL` 分别设置监听地址和目标源站。角色大写，连字符换成下划线。业务网关未单独配置时继承 `ONES_HTTP_ADDR`。内网 URL 只允许 HTTP 或 HTTPS 的协议与主机端口，跨机器传输凭据时使用受保护的网络和 TLS。网关默认超时为 `ONES_HTTP_TIMEOUT` 加 5 秒，可用 `ONES_GATEWAY_TIMEOUT` 指定。
- 外层入口须保留浏览器或应用原始 Host。单租户模式对两侧使用相同的 `ONES_PRIMARY_DOMAIN`，包含已配置的端口。子域模式使用同一组织或账号域名。生产环境按调用方入口区分网关并保留该 Host。只在网关上用 `ONES_GATEWAY_TRUSTED_PROXY_CIDRS` 信任实际 TLS 终止节点，要求它覆盖转发头。在后端用 `ONES_AUTH_TRUSTED_PROXY_CIDRS` 指定网关及可信代理链的来源，确保限流使用正确客户端 IP。可信服务间调用可沿用网关生成的请求 ID。两处默认均不信任任何来源。
- 所有拆分入口都不启动内嵌作业。部署一份独立的 `ones run-workflow-jobs`，按需保留 `run-automation`、`deliver-events`、文件、媒体、Kafka 等[现有工作进程](arch/background-jobs.md)。如迁移期间仍运行旧 HTTP 入口，将旧入口设为 `ONES_WORKFLOW_JOBS=external`。

## 生成与检查

`make wire` 重新生成 `cmd/...` 内全部注入器，覆盖上述七个入口、原 [server](../cmd/server/wire.go)、[archmap](../cmd/archmap/wire.go)、[permission-docs](../cmd/permission-docs/wire.go) 和 CLI 共用库。运行 `make check-wire` 验证生成结果。修改路由归属或权限后运行 `go generate ./internal/server` 同步生成[权限目录](../api/permissions.md)和[网关路由表](../internal/server/gateway/routes_gen.go)。`make check-contracts` 会逐项核对路由归属、凭据边界及生成文件。提交时保留生成文件。

## 验证

默认示例的公开 Host 为 `127.0.0.1:8080`。下列检查不需要真实密钥。

```bash
curl -fsS http://127.0.0.1:8080/open/v1/auth/methods
curl -i -H 'Host: 127.0.0.1:8080' -d 'grant_type=client_credentials' http://127.0.0.1:8081/oauth/token
curl -i http://127.0.0.1:8081/open/v1/auth/session
curl -i -X POST http://127.0.0.1:8080/oauth/token
make check-contracts
go test -mod=readonly ./internal/server -run 'Test(BackendRoute|Gateway|IdentityClient)'
```

预期依次为 200、401（缺少 Basic 凭据）、404、404。使用安装密钥成功换取令牌后，可在同一 Host 上通过开放网关请求 `GET /open/v1/me` 核验安装身份。
