# 用 Helm 部署后端

[aster-server Chart](../deploy/helm/aster-server) 部署五个后端服务、后台进程和数据库迁移任务，以 [`k8s` 发现模式](services.md#kubernetes-发现)和双向 TLS 运行。网关的 Chart 由 [aster-gateway](https://github.com/AsterLabsHQ/aster-gateway) 维护，须装在同一命名空间，并使用同一签发者和信任域。媒体协调进程需要[专用节点](media-processing.md)，不在 Chart 内。

清单已离线校验，尚未在真实集群安装。生产切流前先完成后端与网关的联验。

## 前提

- Kubernetes 1.29 以上，已安装 cert-manager，以及执行 NetworkPolicy 的网络插件。
- PostgreSQL 17。由管理员创建无特权的 LOGIN 账号 `aster_runtime` 和 `aster_{identity,project,workitem,planning,insights,relay}_runtime`，各用独立口令，并允许连接目标数据库。
- 每个命名空间只装一份。服务和服务账号的名称固定，[调用方白名单](services.md#调用方白名单)和证书都引用它们，网关也须在同一命名空间。
- 五个服务各用一个镜像，仓库名为 `aster-<服务名>`，迁移和后台进程用 `aster-server`。[CI](../.github/workflows/ci.yml) 在 `master` 和版本标签通过门禁后发布全部六个，标签相同，例如 `sha-<7 位提交号>`。用 `image.tag` 固定同一个提交的版本，私有仓库另设 `image.pullSecrets`。

## 密钥

Chart 不创建也不接收密钥，只引用同一命名空间里已有的 Secret。

| Secret（默认名） | 键 | 使用方 |
| --- | --- | --- |
| `aster-db-migration` | `url`：迁移属主的连接串 | 只有迁移任务 |
| `aster-db-<服务名>` | `url`：对应 `aster_<服务名>_runtime` 的连接串 | 对应服务 |
| `aster-db-relay` | `url`：`aster_relay_runtime` 的连接串 | 仅 `relay-messages` |
| `aster-db-worker` | `url`：`aster_runtime` 的连接串 | 其余后台进程 |
| `aster-keys` | `webhook-signing-key`，可选的 `identity-key`，均为 Base64 编码的 32 字节密钥 | identity、project、deliver-events |
| `aster-file-store` | `access-key-id`、`secret-access-key` | 启用 `fileStore` 时，处理附件的服务和进程 |

`database.workerSecret` 和 `database.migrationSecret` 必须使用不同的 Secret。迁移和授权都使用 `migration.schema`（默认 `public`）。安装前由迁移属主准备好该 schema，并将各运行账号连接串的搜索路径指向它。目标不存在或迁移属主无权使用时，任务在执行 DDL 前失败。

邮件和 Kafka 的 Secret 见 [values.yaml](../deploy/helm/aster-server/values.yaml) 中的 `mail` 和 `kafka`。使用 Strimzi 时，直接填集群 CA 和 KafkaUser 的 Secret 名。

启用消息中继时，设置 `workers.relay-messages.enabled=true` 和 `kafka.brokers`。按[消息契约](../api/events.md#内部-kafka-传输)预建实际使用的主题，授予中继发布权限。`database.relaySecret` 必须独立于迁移、领域服务和其他后台进程的数据库 Secret。中继默认关闭，参见[启用示例](../deploy/helm/aster-server/ci/full.yaml)。

## 安装

1. 准备签发者，再写自己的 `values.yaml`。至少要有公开域名和签发者。

   ```yaml
   primaryDomain: aster.example.com
   trustedProxyCidrs: [10.42.0.0/16] # 网关 Pod 所在网段
   tls:
     issuerRef: {name: aster-internal}
   ```

2. 安装。任务顺序见[停机与发布](#停机与发布)。安装失败时用 `kubectl -n aster logs job/aster-migration --all-containers` 查看原因。

   ```bash
   helm install aster deploy/helm/aster-server --namespace aster -f values.yaml --wait --timeout 20m
   ```

3. 建立组织。单租户模式只能有一个。命令会输出初始设置链接，请按密钥保管。

   ```bash
   kubectl -n aster exec deploy/workflow-jobs -- ones create-tenant SLUG NAME --owner-login LOGIN --owner-name NAME
   ```

不设 `trustedProxyCidrs` 时，后端把网关当成客户端，所有人共用一份登录限流额度。

## 停机与发布

使用同一发布的镜像和配置。先关闭网关流量并排空本 Chart 之外连接本库的进程。Helm 操作账号须能列出命名空间内的 Deployment 和 Pod。

1. 将所有 API 和 Worker 的副本数设为零。停机时不执行数据库任务。

   ```bash
   helm upgrade aster deploy/helm/aster-server -n aster -f values.yaml --set stopped=true --wait --timeout 20m
   kubectl -n aster get pods -l 'app.kubernetes.io/part-of=aster,app.kubernetes.io/component in (api,worker)'
   ```

2. 等到列表为空，再执行发布命令。Chart 会检查副本数和 Pod，仍在终止的 Pod 也会阻止迁移。

   ```bash
   helm upgrade aster deploy/helm/aster-server -n aster -f values.yaml --set stopped=false --wait --timeout 20m
   ```

3. 安装和发布均先由 Job 的 `migrate` 初始化容器执行迁移，再由 `provision` 容器逐个授权，包括消息中继在内共七个账号。只有 Job 成功后，Helm 才按 `Recreate` 策略启动服务和 Worker。服务就绪后恢复网关流量。

发布失败时保持网关关闭，按失败阶段处理。

- 迁移或授权钩子失败时，保持停机并检查 Job 日志。基线不匹配须重建数据库。修正原因后重跑第 2 步。
- 钩子成功后应用发布失败时，部分 API 或 Worker 可能已启动。重新执行第 1 步设置 `stopped=true`，等到所有相关 Pod 消失，修正原因后再执行第 2 步。

## 进程排空与换根

- 身份服务与调用方使用相同的 RPC 契约，核对[发现模式](services.md#后端发现模式)与双向 TLS 配置。
- 终止宽限由 `drainWaitSeconds` 和 `httpTimeoutSeconds` 按[排空公式](services.md#后端进程与排空)算出，不要用 `env` 另设 `ONES_DRAIN_WAIT` 或 `ONES_HTTP_TIMEOUT`。
- 证书更新后，进程自动读取新文件。换根期间须同时信任新旧两个根，把合并后的 CA 包放进 ConfigMap（例如由 trust-manager 分发），再设 `tls.caBundle.configMap`。步骤见[换根](services.md#后端证书热加载与换根)。

NetworkPolicy 只限制入站：网关可访问五个服务的 HTTPS 端口，四个调用方可访问身份 RPC，后台进程不接受连接。出站目标随集群而变，由部署方另行限制。

## 检查

安装 Helm 3、yq 4 和 jq 后执行 `bash deploy/helm/check.sh`。它离线渲染两套[示例配置](../deploy/helm/aster-server/ci)，核对停机状态、部署策略、迁移与授权顺序、端口、账号、证书和安全设置，并比对 Chart 内的授权脚本与[原件](../deploy/postgres/provision-runtime.sql)。修改授权脚本后，把它复制到 [Chart 的 files 目录](../deploy/helm/aster-server/files)。
