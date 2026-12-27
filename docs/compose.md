# 完整后端一键启动

> **B2 和 B1b 修改了 `0001_baseline.sql`。** 已有本地数据库需要重建。确认项目名和 Docker 上下文无误、所有本地数据均可丢弃后，先执行 `docker compose down -v`，再按下方命令启动并重新设置管理员口令。该命令会删除本项目的全部命名卷，包括数据库、对象和凭据。基线校验和不同会触发 `RuntimeSchemaBehind`，重复执行迁移或切换账号都无法升级旧库。

只需本仓的完整源码。在 `aster-server` 根目录执行以下命令。使用支持健康和一次性任务依赖的 Docker Compose v2 与 BuildKit，首次构建需要访问镜像仓库、Go 模块代理和 GitHub codeload。两个网关按[锁定版本](../deploy/docker/gateway.lock)下载公开模块并验证归档和路由摘要，详见[更新与回滚](services.md#网关版本更新)。不需要相邻检出或私仓凭据。构建器会并行编译多个 Go 入口，请预留充足的内存和磁盘空间。确保回环端口 18080、18081、19000 空闲，内网段 `172.28.145.0/24` 可用。精简发现环境也使用两个网关端口，切换前先停机。无需本机 Go、预制镜像、手配 IP、创建环境文件或预先执行初始化脚本。

```bash
docker compose up -d --build
docker compose ps -a
curl -fsS http://localhost:18080/healthz
curl -fsS -H 'Host: localhost:18080' http://localhost:18081/healthz
```

[单文件 Compose](../compose.yaml) 使用独立项目 `aster-all`。五个初始化任务 `credentials`、`migrate`、`provision`、`tenant`、`kafka-init` 正常退出码均为 0。等两网关健康后再登录。下表列出默认的 16 个常驻容器。

| 服务 | 用途 |
| --- | --- |
| business-gateway、openapi-gateway | 成员和应用入口，分别为 18080 与 18081，使用同一组织 Host `localhost:18080` |
| identity、project、workitem、planning、insights | 领域 HTTP、双向 TLS 身份 RPC 和动态发现，详见[服务边界](services.md) |
| postgres、nacos、kafka、minio | PostgreSQL 17、注册中心、单节点 Kafka 4.1.1、私有 S3 桶 `aster-files` |
| workflow-jobs、automation、deliver-events | 工作流、自动化、Webhook 和通知投递 |
| file-jobs、relay-messages | 上传与回收、[Kafka 消息中继](services.md#kafka-连接) |

`kafka-init` 为五个领域服务各建一个 `aster.<服务名>.v1` 主题，另建项目流主题 `aster.project-stream.v1`。每个主题有三个分区，单副本。Kafka 关闭自动建主题，使用其他目的地前须先建好对应主题。`relay-messages` 只发布经 `AppendMessageTx` 写入的消息。当前业务命令只写[业务事件日志](../api/events.md)，中继队列通常为空。

仅两个网关与 S3 签名请求端口发布到回环。对象服务采用 pgsty 的 MinIO 兼容发行版，关闭管理界面。对象桶沿用应用生成的待确认标签回收规则，未完成的分片由 MinIO 的 48 小时超时策略清理。应用在内网访问 `http://minio:9000`，宿主浏览器和工具直接使用签名 URL 中的 `http://127.0.0.1:19000`。不启动旧单体、前端、可观测性采集器或外部通知接收端。

## 首次登录

以下 Bash 命令需要 curl 与 jq。一次性链接有效期 72 小时，保存在专用卷的 `/seed/owner.txt`。在私有终端直接读入变量，为本机组织管理员 `local-admin` 设置 10 至 256 个字符的密码，并用服务端签发的 Cookie 请求项目列表。命令不输出链接或口令。下次直接使用相同账号和密码向业务网关 `POST /open/v1/auth/session`，JSON 字段为 `login` 和 `password`。

```bash
(
  set -euo pipefail
  umask 077
  cookies=$(mktemp)
  trap 'rm "$cookies"' EXIT
  token=$(docker compose run --rm --no-deps -T --entrypoint cat tenant /seed/owner.txt </dev/null |
    sed -n 's/.*#password-setup=//p')
  read -rs -p '设置 local-admin 密码 ' password
  printf '\n'
  printf '%s\n%s\n' "$token" "$password" | jq -Rn '{token:input,password:input}' |
    curl -fsS -o /dev/null -c "$cookies" -H 'Content-Type: application/json' \
      --data-binary @- http://localhost:18080/open/v1/auth/password-setup:complete
  curl -fsS -b "$cookies" http://localhost:18080/open/v1/projects
)
```

## 停机、保留卷和迁移

命名卷分别保存数据库、注册信息、对象、事件、随机密钥与内部证书。重复运行启动命令可重试失败的初始化，`docker compose down` 保留卷。只在明确丢弃整套本机数据时使用 `down -v`。不要单独重置密钥卷、改变已初始化的网段或把凭据交给不受信任的容器。服务镜像以非 root 用户读取对应的只读凭据。开发证书有效期 14 天。到期后先执行 `docker compose down`，再运行启动命令，让初始化任务更换内部证书并让服务重新加载。原账号、口令与业务数据均保留。

使用过旧版 `aster-infra/compose.all.yaml` 的开发环境也需要重建。先在旧目录核对项目名，确认数据可丢弃后执行 `docker compose -f compose.all.yaml down -v`。不要把旧项目的 `.env`、覆盖文件或 `COMPOSE_FILE` 带到本仓。

## 数据库账号与回滚

五个领域服务与消息中继共用 PostgreSQL 的 `ones` 数据库和 `public` schema。各自只读挂载 `<服务名>_db` 卷，从 `/secrets/db/env` 读取 `ONES_DATABASE_URL`，账号为 `aster_<服务名>_runtime`。其中 `relay-messages` 挂载 `relay_db`，只用 `aster_relay_runtime`。网关不挂载数据库凭据。其余独立工作进程和单体模式 `ones serve` 使用 `database` 卷中的共享运行账号 `aster_runtime`（新增对象默认无权）。

首次启动时，`credentials` 在 `state` 卷中为每个账号分别生成并保存随机口令，后续启动复用。`migrate` 安装[按服务生成的授权清单](arch/architecture-guard.md)，`provision` 创建缺少的账号并逐个重新授权。在基线相同的数据库上更新授权时，重新构建并运行这两个任务即可。已创建的账号不会自动更改口令。

保卷升级前先部署兼容读端。账本从 #111 单行基线升级后仅允许向前修正。授权按角色分别提交，失败可重跑。若并发索引留下 `applying` 行，按[迁移恢复说明](arch/architecture-guard.md#非事务索引与恢复)核实并处理，再继续发布。

如果需要临时回滚到单账号，先确认 `provision` 已正常退出。在本地保存以下内容为 `single-role.yaml`，只覆盖这五个进程的数据库挂载。

```yaml
services:
  identity: &shared
    volumes: [database:/secrets/db:ro]
  project: *shared
  workitem: *shared
  planning: *shared
  insights: *shared
```

执行 `docker compose -f compose.yaml -f single-role.yaml up -d`，再检查 `docker compose ps -a`。这会取消五个进程之间的表级隔离，保留原服务账号、凭据和数据。修复授权后执行 `docker compose -f compose.yaml up -d --build` 恢复隔离。

## 可选媒体

媒体预览需要按[专用媒体节点说明](media-processing.md)在独立 Linux 主机部署 gVisor 启动器，配置沙箱镜像、资源限制、可信网络和 TLS 1.3 双向认证。准备启动器的 HTTPS 源地址和独立证书目录，目录含 `ca.pem`、`client.pem`、`client.key` 且容器 uid 10001 可读。客户端证书的 DNS SAN 须匹配启动器配置。下列示例的主机名和目录需替换为真实部署值。

```bash
export ONES_MEDIA_LAUNCHER_URL=https://media.example.invalid:9443
export ASTER_MEDIA_CERT_DIR=/etc/aster/media-client
docker compose --profile media up -d --build
```

此配置只添加 `media-jobs` 协调进程，不会在 Compose 宿主安装特权运行时。没有专用节点时保留默认配置，原件上传和下载可用。启用后使用 `docker compose --profile media ps -a` 和 `docker compose --profile media down` 查看状态和保卷停机。

## 构建与校验

业务镜像使用[后端 Dockerfile](../deploy/docker/backend.Dockerfile)和本仓 Go 源码。[初始化镜像](../deploy/all/Dockerfile)只复制 [凭据生成](../deploy/all/prepare.sh)、[进程密钥分发](../deploy/all/credentials.sh)、[服务初始化](../deploy/all/provision.sh)和[数据库授权](../deploy/postgres/provision-runtime.sql)所需的文件。两者都不依赖 Git 元数据。默认服务不绑定宿主目录。凭据保存在专用卷，各服务只读挂载所需的部分。不要分享密码设置链接、会话、密钥或卷内容。

安装 Bash 和 jq 后，执行 `bash deploy/all/check.sh` 离线检查默认拓扑、构建路径、脚本和媒体配置。使用 `docker compose config --services` 核对 21 项，启用媒体后共 22 项。
