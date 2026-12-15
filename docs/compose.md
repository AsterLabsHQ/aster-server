# 完整后端一键启动

只需本仓的完整源码。在 `aster-server` 根目录执行以下命令。使用支持健康和一次性任务依赖的 Docker Compose v2 与 BuildKit，首次构建需要访问镜像仓库、Go 模块代理和 GitHub codeload。两个网关按[锁定版本](../deploy/docker/gateway.lock)下载公开模块并验证归档和路由摘要，详见[更新与回滚](services.md#网关版本更新)。不需要相邻检出或私仓凭据。构建器会并行编译多个 Go 入口，请预留充足的内存和磁盘空间。确保回环端口 18080、18081、19000 空闲，内网段 `172.28.145.0/24` 可用。精简发现环境也使用两个网关端口，切换前先停机。无需本机 Go、预制镜像、手配 IP、创建环境文件或预先执行初始化脚本。

```bash
docker compose up -d --build
docker compose ps -a
curl -fsS http://localhost:18080/healthz
curl -fsS -H 'Host: localhost:18080' http://localhost:18081/healthz
```

[单文件 Compose](../compose.yaml) 使用独立项目 `aster-all`。五个初始化任务 `credentials`、`migrate`、`provision`、`tenant`、`kafka-init` 正常退出码均为 0。等两网关健康后再登录。下表列出默认的 17 个常驻容器。

| 服务 | 用途 |
| --- | --- |
| business-gateway、openapi-gateway | 成员和应用入口，分别为 18080 与 18081，使用同一组织 Host `localhost:18080` |
| identity、project、workitem、planning、insights | 领域 HTTP、双向 TLS 身份 RPC 和动态发现，详见[服务边界](services.md) |
| postgres、nacos、kafka、minio | PostgreSQL 17、注册中心、Kafka 4.1.1 单节点三分区主题 `aster-events`、私有 S3 桶 `aster-files` |
| workflow-jobs、automation、deliver-events | 工作流、自动化、Webhook 和通知投递 |
| file-jobs、relay-events、project-events | 上传与回收、事件中继、Kafka 投影 |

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

从旧版 `aster-infra/compose.all.yaml` 迁移时，在旧目录执行 `docker compose -f compose.all.yaml down`，再到本仓执行开头的启动命令。新入口复用 `aster-all` 项目的原有 15 个卷，另建 5 个服务数据库凭据卷。原账号和密码保留，无需再次设密。曾用 `-p` 或 `COMPOSE_PROJECT_NAME` 指定项目名时，两边都沿用该值。使用相同的容器引擎和上下文，用 `docker compose config --format json | jq -r '.name, .volumes[].name'` 核对项目名和卷名，与 `docker volume ls` 中的已有卷对照，禁止混用其他项目的卷。不要把旧项目的 `.env`、覆盖文件或 `COMPOSE_FILE` 带到本仓。原运维仓的独立 PostgreSQL 和精简发现项目仍由各自入口管理。

## 数据库账号与回滚

五个领域服务共用 PostgreSQL 的 `ones` 数据库和 `public` schema。每个服务只读挂载自己的 `<服务名>_db` 卷，从 `/secrets/db/env` 读取 `ONES_DATABASE_URL`，账号为 `aster_<服务名>_runtime`。网关不挂载数据库凭据。独立的 `ones` 工作进程和单体模式 `ones serve` 继续使用 `database` 卷中的全量运行账号 `aster_runtime`。

从单账号版本升级前先执行 `docker compose down`，保留所有卷。重新构建启动时，`credentials` 在 `state` 卷中为五个账号分别生成并保存随机口令，后续启动复用。`migrate` 安装[按服务生成的授权清单](arch/architecture-guard.md)，`provision` 创建缺少的账号并逐个重新授权。授权变化后也要重新构建并运行这两个任务。已创建的账号不会自动更改口令。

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

### B1a 保卷升级手工验收

准备独立的 Docker 测试环境、B1a（`4b1fbc4f`）与当前 B2 两份源码。以下步骤使用同一 Bash 会话，先设置 `COMPOSE_PROJECT_NAME=aster-b2-upgrade` 并导出，确认此项目尚无卷。全程保持 Docker 上下文和项目名一致，停机只用 `docker compose down`，保留全部卷。

1. 在 B1a 根目录执行 `docker compose up -d --build`。完成上文的首次登录，记录组织与管理员数据。运行下方检查，把 `snapshot` 输出保存到仓库外的临时文件。此时数据库连接使用 `aster_runtime`。
2. 在 B1a 执行 `docker compose down`，切到 B2 根目录执行 `docker compose up -d --build`。确认 `migrate` 和 `provision` 成功，五个 HTTP 服务分别使用专属账号，工作进程仍使用共享账号。
3. 在 B2 执行 `docker compose down` 后再次执行 `docker compose up -d`。检查原账号和数据仍可用，五个服务继续使用各自的数据库账号。
4. 按上文准备 `single-role.yaml`，执行 `docker compose -f compose.yaml -f single-role.yaml up -d --force-recreate`。确认原五个专属账号的连接消失，HTTP 和工作进程均使用 `aster_runtime`。

每轮等待五个初始化任务退出码为 0、17 个常驻进程运行、所有带健康检查的服务健康。检查两个网关均返回成功，使用原管理员口令登录并打开项目列表。升级、二次启动和回滚后分别用 `snapshot | diff -u "$before" -` 对比，结果应为空。账号检查在网关产生请求后执行。

```bash
export COMPOSE_PROJECT_NAME=aster-b2-upgrade
snapshot() {
  docker compose exec -T postgres psql -XAt -v ON_ERROR_STOP=1 -U ones -d ones -c \
    'SELECT t.id, t.slug, t.created_at, m.id, m.user_id FROM tenants t JOIN tenant_members m ON m.tenant_id=t.id ORDER BY t.id,m.id'
}
# 仅在 B1a 首次登录后保存一次
before=$(mktemp)
snapshot > "$before" && test -s "$before"

# 每轮执行
docker compose ps -a
curl -fsS http://localhost:18080/healthz
curl -fsS -H 'Host: localhost:18080' http://localhost:18081/healthz
docker compose exec -T postgres psql -XAt -U ones -d ones -c \
  "SELECT usename,count(*) FROM pg_stat_activity WHERE datname='ones' AND usename LIKE 'aster%runtime' GROUP BY usename ORDER BY usename"
```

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

安装 Bash 和 jq 后，执行 `bash deploy/all/check.sh` 离线检查默认拓扑、构建路径、脚本和媒体配置。使用 `docker compose config --services` 核对 22 项，启用媒体后共 23 项。
