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

2. 安装。迁移任务先运行 `ones migrate`，再给七个账号授权，包括消息中继账号。任一步失败，安装即停止，用 `kubectl -n aster logs job/aster-migration --all-containers` 查看原因。

   ```bash
   helm upgrade --install aster deploy/helm/aster-server --namespace aster -f values.yaml
   ```

3. 建立组织。单租户模式只能有一个。命令会输出初始设置链接，请按密钥保管。

   ```bash
   kubectl -n aster exec deploy/workflow-jobs -- ones create-tenant SLUG NAME --owner-login LOGIN --owner-name NAME
   ```

不设 `trustedProxyCidrs` 时，后端把网关当成客户端，所有人共用一份登录限流额度。

## 升级、回退和换根

- `helm upgrade` 先迁移和授权，再滚动更新。迁移只向前，`helm rollback` 只换回旧镜像，不退数据库。只有版本说明注明兼容时才能这样回退。
- 身份 RPC 有不兼容变化时，按[发现模式](services.md#后端发现模式)的顺序先单独升级 `identity`。
- 终止宽限由 `drainWaitSeconds` 和 `httpTimeoutSeconds` 按[排空公式](services.md#后端进程与排空)算出，不要用 `env` 另设 `ONES_DRAIN_WAIT` 或 `ONES_HTTP_TIMEOUT`。
- 证书更新后，进程自动读取新文件。换根期间须同时信任新旧两个根，把合并后的 CA 包放进 ConfigMap（例如由 trust-manager 分发），再设 `tls.caBundle.configMap`。步骤见[换根](services.md#后端证书热加载与换根)。

NetworkPolicy 只限制入站：网关可访问五个服务的 HTTPS 端口，四个调用方可访问身份 RPC，后台进程不接受连接。出站目标随集群而变，由部署方另行限制。

## 检查

安装 Helm 3、yq 4 和 jq 后执行 `bash deploy/helm/check.sh`。它离线渲染两套[示例配置](../deploy/helm/aster-server/ci)，核对端口、账号、证书和安全设置，并比对 Chart 内的授权脚本与[原件](../deploy/postgres/provision-runtime.sql)。修改授权脚本后，把它复制到 [Chart 的 files 目录](../deploy/helm/aster-server/files)。
