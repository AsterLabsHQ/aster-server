# 专用媒体节点

一个实例同一时间只接收一次尝试。只有启动器具备本机建沙箱权限。业务进程、协调器、镜像进程均没有 Docker socket 或通用运行时 API。节点不需要安装 Docker 或 containerd。启动器使用固定版本的 [runsc 直接运行 OCI bundle](https://gvisor.dev/docs/user_guide/quick_start/oci/)，每次创建独立沙箱。[containerd + runsc shim](https://gvisor.dev/docs/user_guide/containerd/quick_start/) 只用于 CI 对照验证，不会在生产启动失败时接管。

## 部署

使用单用途 Linux amd64 节点。验收基线为 Ubuntu 24.04、systemd 255、统一 cgroup v2、可用的 cpu/memory/pids 控制器、swap 控制和 clone3。服务依赖 [DelegateSubgroup](https://man7.org/linux/man-pages/man5/systemd.resource-control.5.html) 将启动器放在 manager 子组，保留默认 system.slice 和服务名。限制入站为协调器，运行期阻断节点对业务网络的出站访问。保持节点和协调器时钟同步。没有 runsc、缺少强制隔离能力或本地仅有 Windows 时，预览应显示不可用。

1. 从本目录构建并安装。准备足够的专用暂存磁盘。安装脚本只支持 Linux amd64，下载并校验固定的 [gVisor 发行包](https://gvisor.dev/docs/user_guide/install/)。在生产升级前先停止接单、排空任务，确认安装包摘要后更新。

   ```sh
   sudo apt-get install ca-certificates curl zstd skopeo umoci python3 util-linux
   sudo bash install-runsc.sh
   go build -trimpath -o ./aster-media-launcher .
   sudo install -m 0755 ./aster-media-launcher /usr/local/sbin/aster-media-launcher
   sudo install -m 0644 aster-media.service /etc/systemd/system/
   sudo install -d -m 0700 /etc/aster-media
   ```

2. 通过受信发布渠道确认镜像身份和平台清单 SHA-256，再执行 `sudo bash prepare-rootfs.sh "$IMAGE"`。变量使用完整的 `registry.example.org/team/media@sha256:<64 位小写十六进制>`。只接受单平台 OCI manifest 及 tar/gzip 层，拒绝标签、索引、特殊文件和硬链接。脚本校验各层、在独立目录降权解包，原子安装到 `/var/lib/aster-media/images/<digest>/rootfs`。重复安装相同摘要会报错。镜像提供可由 UID 65532 执行的 `/usr/local/bin/aster-media`，唯一参数为配方 ID。镜像不得携带密钥。安装器忽略镜像命令和环境。
3. 将[配置示例](launcher.example.json)写入 `/etc/aster-media/launcher.json`，修改监听地址、协调器 DNS SAN 和配方映射。值仅填已安装的摘要 hex，发布新配方分配新 ID。将服务端证书链、私钥、专用客户端 CA 分别放在同目录 `server.crt`、`server.key`、`coordinator-ca.crt`。目录和文件由 root 持有，文件权限 0600。客户端须校验服务端 CA 和名称。启动器要求 TLS 1.3、可信客户端证书链和明确匹配的 DNS SAN。
4. 执行 `sudo systemctl daemon-reload` 和 `sudo systemctl enable --now aster-media.service`。检查 `systemctl status aster-media.service` 和 `journalctl -u aster-media.service`。配置或证书更新后排空并重启。服务启动时独占工作目录，清理遗留 cgroup 和暂存目录，验证 runsc 与资源控制能力。清理失败时保持不可用，禁止改用其他运行时。

## 资源与文件

| 配置 | 默认值 | 作用 |
|---|---:|---|
| CPUs | 2 | 每次尝试整个 cgroup 的 CPU 配额 |
| MemoryMiB | 2048 | 包含运行时、解析器、临时文件和 tmpfs 输出的内存上限，禁用 swap |
| InputMiB | 20480 | 暂存原件上限。协调器遇到超限应保留原件并提示无法生成预览 |
| OutputMiB | 2200 | 独占 tmpfs 上限，另核对输出逻辑大小总和 |
| TimeoutSeconds | 1800 | 从开始接收原件到取回结果的硬截止时间，续租不重置 |

内存与输出限额同时生效。默认内存低于输出上限，需要大输出时按完整产物、编解码峰值和沙箱开销同时配置内存。宿主 cgroup 上限 256 个任务，包含运行时线程。沙箱内限制 64 个进程、128 个文件描述符和 256 MiB 临时目录。启动器先设 [cgroup v2 控制器](https://docs.kernel.org/admin-guide/cgroup-v2.html)，再用 CLONE_INTO_CGROUP 启动 runsc，禁用 runsc 自行迁移 cgroup。取消时杀掉整个组，确认清空后才允许交付结果或复用槽位。

沙箱只能读本次 `/input/source`，向 `/output` 写平铺文件。根文件系统只读，禁提权，无网络和业务凭据。启动器仅在进程成功退出后列出 1–32 个普通单链接文件，文件名匹配 `[A-Za-z0-9][A-Za-z0-9._-]{0,95}`。结果仍不可信，协调器必须按配方验证文件白名单、大小和散列。媒体内容解析和二次探测始终留在沙箱内。

## 协调器协议

路径固定为 `/v1/attempts/{attempt}/{recipe}`。每次尝试生成全新的 32 位小写十六进制随机 ID。配方 ID 匹配 `[a-z][a-z0-9-]{0,62}`，且必须出现在部署配置。禁止传命令、URL、路径或镜像。控制响应含 `attempt`、`recipe`、`state`，产物可读时附 `files` 名单。

| 请求 | 约定 |
|---|---|
| PUT 原件 | 明确 Content-Length，正文为字节流。带 X-Input-SHA256 小写 hex 和 X-Lease-Until（RFC 3339 绝对时间，未来最多 60 秒）。校验完毕后返回 202。同一活跃尝试、配方和摘要重放返回当前状态 |
| PUT 空正文 | 同一组头，仅可延长当前存活尝试的租约。初次上传未返回时也要通过并行连接续租。仅在数据库续租成功后发送新的实际租约截止时间 |
| GET | 查询 staging、running、ready、failed 或 canceled。仅 ready 可用 `?file=<名单内文件名>` 逐个读取原始字节，下载期间继续续租 |
| DELETE | 立即撤销结果访问并触发回收。失租、主动取消或结果消费完毕均应发送。即使取消先于启动到达，也会在本进程保留 60 秒回执 |

413 表示输入超限或长度未知，422 表示暂存或摘要校验失败，429 表示节点正忙，409 表示尝试冲突或已撤销。节点重启会清空本地尝试，查询返回 404 后由协调器核对数据库租约再以新 ID 重试。启动器没有数据库、对象存储或发布权限。协调器提交派生物清单时必须在同一事务再次检查租约令牌、对象代次和业务状态。任何失租后的在途字节都必须丢弃。

## 版本和验证

本目录独立构建，启动器和[主仓集成测试](../../../scripts/media-test/ci.sh)使用相同源码。初始版本取自原 CI 固定的 `AsterLabsHQ/aster-infra` 提交 `30a4d4ca0eb0c07db945420161154572c021759a` 的 `media/`，模块路径和 Go 工具链跟随主仓。运维仓可独立部署其版本。跨版本部署前须核对上面的协议、配方和资源限制。

在本目录执行 `go test -mod=readonly ./...` 和 `go build -mod=readonly -trimpath -o ./aster-media-launcher .`。完整的[媒体验收](../../../docs/media-processing.md)使用一次性 Ubuntu 24.04 虚拟机、PostgreSQL 17 和真实 gVisor 节点，运行前核对 CI 的依赖与系统改动。
