# Kubernetes 完全离线资源收集工具（Ansible 配套）

一个 Go 入口收集现有 Ansible playbook 所需的两类资源：

1. **安装包**：节点所需的 containerd、runc、CNI、nerdctl、containerd.service、Flannel/Calico 清单、kubeadm/kubelet/kubectl、kubernetes-cni、cri-tools、chrony、bash-completion、kube-proxy 用户态工具（向导可选 nftables/iptables，默认按版本自动推荐）及 RPM/DEB 依赖；另含 `ansible-pip-pkgs/`（Ansible wheel 离线包，仅控制机使用，通过 Python 虚拟环境安装，不污染系统环境）。
2. **容器镜像**：Kubernetes 控制平面、kube-proxy、pause 和所选网络插件镜像，按 master/node 分包。

两类资源的 `.tar.gz` 和 SHA256 统一在 `output/archives/` 生成，上传到客户控制机后解压到同一个 `k8s-ansible/k8s-pkgs/`，再运行现有 Ansible 离线 playbook。

> 默认镜像加速源为 **DaoCloud**（免费，支持 AMD64/ARM64），备选 **gh-proxy**（免费公益前缀代理，同样支持 AMD64/ARM64）和 UCloud（需要 AK/SK，当前实测仅支持 AMD64）。本工具只负责基础 Kubernetes 集群的资源收集和打包，不包含 Ingress、存储、监控、日志或中间件，也不直接执行 Kubernetes 安装。

## 1. 文件说明

| 文件/目录 | 作用 | 是否手工维护 |
|---|---|---|
| `k8s-offline-install.go` | 联网收集机唯一入口：清单、加速检测、镜像及安装包下载打包 | 是 |
| `k8s-offline-deploy.sh` | 服务器端入口：自动定位压缩包、校验解压、安装 Ansible、生成机器清单并执行部署 | 是 |
| `go.mod` / `go.sum` | Go 依赖及校验信息 | 由 Go 工具维护 |
| `image-acceleration.yaml` | 加速平台开关、域名、仓库名和环境变量引用 | 是，不写真实 AK/SK |
| `README.md` | 使用说明 | 是 |
| `output/archives/k8s-offline-packages-*-linux-*/` | 按版本、系统、架构分目录：两个单独包、可复用整合包及 SHA256，以及打包用的解压材料 | 否 |
| `output/manifests/accelerated-images.tsv` | 生成的节点范围、原始镜像、加速地址映射 | 否，检测和下载直接读取 |
| `output/manifests/k8s-offline-install.md` | 生成的可读镜像清单 | 否，每次重新生成时覆盖 |
| `output/manifests/k8s-offline-install-state.yaml` | 记录版本、架构、插件、加速源、目标系统和时间 | 否，用于复用上次配置 |
| `output/manifests/` | 加速映射 TSV、可读清单 MD 和状态 YAML | 否 |

**所有生成产物统一位于 `output/`，按 archives（按版本分目录的全部压缩包及打包材料）、manifests（清单和状态）两类管理**，打开后即可直接找到待上传压缩包或生成清单。整个 `output/` 已加入 Git 忽略规则。不需要编译二进制；收集阶段不需要独立 Shell 脚本，服务器端部署使用 `k8s-offline-deploy.sh`。

## 2. 主菜单

在本目录执行：

```bash
go run k8s-offline-install.go
```

显示：

```text
请选择操作：
  1. 新获取资源（生成镜像清单，可继续下载安装包）
  2. 检测镜像（检查就绪和架构，可继续下载镜像）
  3. 下载离线安装包（containerd、Kubernetes、插件 YAML、Ansible wheel 等）
  0. 退出（也可输入 q）
```

资源生成向导支持输入 `b`、`back` 或“返回”：

- 架构步骤：返回主菜单。
- 版本步骤：返回架构选择。
- 插件步骤：返回版本选择。
- 加速源步骤：返回插件选择。
- 操作系统版本步骤：返回系统类型；系统类型步骤返回主菜单。

返回只撤销当前选择，不删除或覆盖已有清单和离线包。

### 2.1 选择 1：生成清单，可继续下载安装包

依次输入：

1. 目标架构：ARM64 或 AMD64。
2. Kubernetes 版本：程序先从 `https://dl.k8s.io/release/stable.txt` 获取官方最新稳定版，**直接回车即选择该最新版**；也可输入完整版本 `v1.37.4`，或 minor 版本 `1.37` 解析该分支最新补丁。
3. kube-proxy 模式：先提示当前版本自动推荐的模式及依据（v1.33+ 推荐 nftables），回车采纳；也可改选 iptables（官方同样支持）。v1.30 及更早版本只有 iptables。
4. 网络插件：Flannel 或 Calico。
5. 镜像加速源：DaoCloud、gh-proxy 或 UCloud。**选择了 ARM64 架构后，UCloud 不会出现在加速源菜单中**（UCloud 仅支持 AMD64，需要 AK/SK 和仓库配置，定位为最终备选）。

程序会从对应 Kubernetes 版本的 kubeadm 官方源码解析 etcd、CoreDNS、pause，从插件官方 YAML 实时提取镜像。生成清单后进入安装包向导：选择客户节点的操作系统，核对下载计划后确认执行，节点依赖与 Ansible wheel 在对应容器中分别收集。

检测到已有配置时，不再用 `n` 直接退出，而是提供：

```text
1. 修改配置（默认）
2. 沿用上次配置并继续
3. 返回主菜单
```

选择修改后可重新选择版本；选择沿用时不再重复询问。如果架构、Kubernetes 版本、插件、加速源和产物均未变化，会跳过清单重建，但仍可继续下载安装包。

### 2.2 选择 2：检测并下载镜像

- 读取现有 `output/manifests/accelerated-images.tsv`，不重复询问版本和插件。
- DaoCloud 和 gh-proxy 均通过标准 Registry manifest 和匿名 Bearer Token 检查目标架构是否真实存在，不只是检查 tag。两者都是前缀代理模式（DaoCloud 拼接 `m.daocloud.io/<原始镜像>`，gh-proxy 拼接 `gh-proxy.org/docker/<原始镜像>`），拉取的镜像 digest 与官方一致。
- UCloud 通过 `GetImageTag` 检查 tag，并在 API 调用前阻止 ARM64：ARM64 目标下加速源菜单会**直接隐藏 UCloud**；上次配置是 UCloud 而本次架构为 ARM64 时，沿用配置会自动回退到 DaoCloud 并提示。
- **加速源切换自动重映射**：TSV 是生成清单时的产物，检测时换了加速源（如 DaoCloud → gh-proxy），程序会按原始镜像重新计算加速地址并回写 TSV，无需重新生成清单；镜像 digest 不变，往返切换无损。
- 全部检测通过后，输入 `y` 才会调用本机 Docker 下载、恢复原始镜像名并按 master/node 打包。
- **拉取自动重试**：单个镜像 `docker pull` 失败（镜像站回源中断，典型报错 `short read: expected N bytes but got M: unexpected EOF`）会按 5s → 15s → 30s 间隔重试 3 次，共 4 次尝试。
- **单镜像失败不中断整轮**：失败的镜像记录在案，继续拉取后面的镜像，结束时汇总"完成 N/M、失败清单"。
- **断点续跑**：已完整导出的镜像 tar（先写 `.part` 再改名，避免半截文件被误判为完成）保留在 `k8s-accelerated-images-linux-<arch>.tmp/`；重新运行本步骤会自动跳过它们，只补拉失败的镜像。全部成功后才整体改名为正式目录并生成 `.tar.gz` 与 `.sha256`。

### 2.3 选择 3：按上次配置下载安装包

直接复用上次的 Kubernetes 版本、架构和插件，只询问节点目标环境。适合以下情况：

- 第一次生成清单时跳过了安装包下载。
- 上次下载中途失败，需要重新执行。
- 同一套 Kubernetes/插件资源需要分别生成不同操作系统的安装包。

镜像或安装包开始下载前，程序会检测对应的同名解压目录、`.tar.gz` 和 `.sha256`。存在同名产物时会逐个列出并询问是否覆盖：输入 `y` 才重新下载并替换；直接回车或输入 `n` 会保留现有产物，且不会启动 Docker 下载。没有同名产物时不增加该提示。

## 3. 目标操作系统支持

收集容器始终以**本机原生架构**运行（Apple Silicon 上跑 arm64 容器、Intel 上跑 amd64 容器，无需 qemu 模拟），目标包架构由容器内脚本通过 `TARGET_ARCH` 参数化完成，**任意架构的联网收集机都能产出任意目标架构的离线包**：

- RPM：`dnf --forcearch=<目标架构>` + 空 installroot（fakeroot），复制容器原生 repo/vars/os-release/GPG key 后显式传 `--releasever`。依赖解析是纯文本层操作，不执行包内二进制，下载结果零容器架构混入。
- DEB：`dpkg --add-architecture <目标架构>`，Ubuntu 容器按架构拆分源（amd64 必须指向 archive.ubuntu.com，ports 源无非 amd64 索引；suite 从 codename 动态取，Debian 容器 deb.debian.org 双架构齐全无需拆源），下载统一走 `pkg:arch=ver` 形式并带裸包名回退，落盘后核对文件名剔除容器架构混入。
- Ansible wheel：`pip download --platform manylinux*_<目标架构>` 多标签 + `--abi <cp版本>,abi3`；pip `--implementation` 必须传小写 `cp`（`platform.python_implementation()` 的 `CPython` 全名会静默匹配不到任何 wheel）。

以上方案均已在 arm64 容器 → amd64 目标（及同架构）场景实测通过：RPM 133 包、DEB 三发行版 70–85 包、wheel 10 个，全部零容器架构混入。

主菜单合并为三类，进入后再选具体版本：

| 系统类型 | 第二级版本 | 包格式 |
|---|---|---|
| RHEL 系列（Rocky / Alma / RHEL） | 10 / 9 / 8 | RPM |
| Ubuntu / Debian | Ubuntu 24.04 / 22.04、Debian 12 | DEB |
| 银河麒麟高级服务器 | V10 SP3 / SP3 2403 / SP2 / SP1 | RPM |

**同一系列的包名清单相同，但 RPM/DEB 文件和依赖版本不通用。** 例如 Rocky 8/9/10 都需要 containerd、runc、chrony 等相同组件，但 glibc、systemd 等依赖版本不同，所以仍需选择实际主版本。版本页输入 `b` 可返回系统类型页。

Rocky、Ubuntu、Debian 镜像默认经 DaoCloud 的 Docker Hub 映射拉取。麒麟四个版本均使用对应的官方 `cr.kylinos.cn/kylin/kylin-server-platform` 镜像；platform 镜像包含包管理器，不能使用不含包管理器的 micro 镜像。

### 3.1 麒麟不同版本的包差异

经麒麟官方 base 仓库核对，服务器版不同 SP 的包名基本一致，但版本和依赖会变化：

| 麒麟版本 | chrony | bash-completion | conntrack-tools |
|---|---|---|---|
| V10 SP1 | `3.4-3.ky10` | `2.8-9.ky10` | `1.4.4-9.ky10` |
| V10 SP2 | `3.5-3.p01.ky10` | `2.10-1.ky10` | `1.4.6-2.ky10` |
| V10 SP3 | `3.5-3.p01.ky10` | `2.10-1.ky10` | `1.4.6-2.ky10` |
| V10 SP3 2403 | `3.5-3.p01.ky10` | `2.10-1.ky10` | `1.4.6-3.ky10` |

因此工具复用包名清单，但在对应 SP 的官方容器和仓库中重新解析全部依赖。麒麟桌面版使用 DEB，不能与这里的高级服务器版 RPM 混用；Kubernetes 集群节点应按实际服务器产品选择。

### 3.2 其他版本或国产化兼容系统

可通过 `OFFLINE_OS_IMAGE` 指定与客户环境一致的收集镜像：

```bash
OFFLINE_OS_IMAGE=registry.example.com/os/kylin:v10-sp2 \
  go run k8s-offline-install.go
```

然后选择麒麟目标（RPM），或选择最接近的 RHEL 目标（RPM）。自定义镜像必须：

- 与客户系统主版本和软件源兼容。
- 包含 `bash`、`dnf`/`apt` 及可用的系统软件源。
- 提供目标 `linux/amd64` 或 `linux/arm64` 架构。

**不要把 Rocky RPM 当作所有国产化系统的通用依赖。** 麒麟不同 SP、定制仓库或其他发行版应使用自己的系统镜像和软件源。

### 3.3 Ansible wheel 收集

Ansible 只安装在控制机，master/node 不需要安装；且**不再以 RPM/DEB 形式打进离线包**（避免与客户机已装系统包发生版本冲突）。收集阶段在本机原生架构的 Linux 容器里执行 `pip download`，通过多 `--platform` 标签强制目标架构（如 arm64 容器产出 x86_64 wheel），把 Ansible 及全部 Python 依赖下载为 wheel，存入安装包的 `ansible-pip-pkgs/`。二进制 wheel（cryptography、cffi 等）的平台标签与客户控制机架构一致，与收集机架构无关。服务器端 `k8s-offline-deploy.sh` 检测已有 Ansible 可用时直接复用；否则在 Python 虚拟环境中离线安装，不污染系统 Python。

### 3.4 多系统覆盖现状

playbook 按 `ansible_facts['os_family']` 分 RedHat / Debian 两套分支，01 号 play 第一步就 assert 只支持这两系（不认识的系统立即中止，不会装到一半）。

| 目标系统 | 收集 | 部署 | 卸载 | 现状 |
|---|---|---|---|---|
| Rocky 10（arm64） | ✅ | ✅ | ✅ | **已实跑**：部署 + 卸载 + 重跑卸载均一次通过 |
| Rocky / Alma / RHEL 8、9 | ✅ | ✅ | ✅ | 与 Rocky 10 同一套 RPM 分支，未逐版本实跑 |
| 银河麒麟 V10 SP1 / SP2 / SP3 / SP3 2403 | ✅ | ⚠️ | ⚠️ | 依赖麒麟被 ansible 判定为 `os_family=RedHat`，**未实跑** |
| Ubuntu 24.04 / 22.04、Debian 12 | ✅ | ⚠️ | ⚠️ | DEB 分支已补齐（见下），**未实跑** |

Debian 系与麒麟在首次实跑时必须确认的点：

- **麒麟 `os_family`**：01 号 play 的 assert 只放行 `RedHat` / `Debian`。麒麟服务器版若被判成别的 `os_family`，会在第一步就中止（不会装坏，但要知道原因）。核对方法：节点上执行 `ansible -i inventory.ini all -m setup -a 'filter=ansible_os_family'`。
- **离线 DEB 安装的基础系统包过滤**：收集端用 `apt-rdepends` 抓的是完整递归依赖闭包，`debs/` 里会带 `systemd` / `libc6` / 内核镜像。01 号 play 的 DEB 分支已跳过 `systemd*`、`libsystemd*`、`libc6*`、`linux-image-*`、`linux-headers-*`、`linux-modules-*`、`linux-base`、`init`、`initscripts`、`dpkg`、`apt*`（RPM 分支对应跳过 `systemd` / `systemd-*` / `kernel` / `kernel-*`）。跳过导致的依赖不满足由 `apt-get` 明确报错，不会静默装一半。
- **`/bin/sh` 是 dash**：Debian 系 `/bin/sh` 指向 dash，不支持 here-string（`<<<`）与 `set -o pipefail`。playbook 内所有 `shell` 任务已按 POSIX 校验（`dash -n` 全通过），新增 shell 任务请同样用 `dash -n` 过一遍，不要引入 `<<<`、`[[ ]]`、数组、进程替换。
- **离线 DEB 的三件套来自 01 号 play**：03 号 play 的 apt 安装任务全部带 `not offline_mode` 跳过，离线模式下三件套由 01 号 play 一次性从 `debs/*.deb` 装完；03 号 play 有显式校验任务，缺失时直接指向 01。
- **nftables 模式的内核下限**：所有系统都要求内核 ≥ 5.13（kube-proxy nftables 官方要求），01 号 play 会 assert。
- **卸载的归属保护**：99.6 / 99.6.1 删除文件前用 `rpm -qf`（RPM 系）或 `dpkg -S`（DEB 系）确认不属于系统包，属于系统包的一律保留；DEB 系早先没有 dpkg 分支，`/opt/cni` 这类由 `kubernetes-cni` deb 拥有的目录会被无条件删除。

## 4. 安装包内容

默认组件版本与当前 Ansible 笔记一致：

| 组件 | 默认版本 | 环境变量覆盖 |
|---|---|---|
| containerd | `2.4.1` | `CONTAINERD_VERSION` |
| runc | `1.5.2` | `RUNC_VERSION` |
| CNI plugins | `v1.9.1` | `CNI_VERSION` |
| nerdctl | `2.4.1` | `NERDCTL_VERSION` |
| Kubernetes 三件套 | 跟随用户输入 | 无 |
| Flannel / Calico | 跟随清单解析结果 | `FLANNEL_VERSION` / `CALICO_VERSION` |

**组件版本不需要用户选择，工具会按 K8s 版本自动校验兼容性**（校验不通过直接报错，离线包不会带病生成）：containerd 按 [官方支持矩阵](https://github.com/containerd/containerd/blob/main/RELEASES.md) 核对最低版本——K8s 1.32→2.0.1+、1.33→2.0.4+、1.34→2.0.6+、1.35→2.1.5+、1.36→2.2.0+、1.37+→2.3.0+/2.4.0+；K8s 1.25–1.31 官方未列最低线，按 CRI v1 硬边界要求 containerd 1.6.15+（建议 1.7.24+）。另有两条硬边界：containerd 2.x 不能配 K8s ≤ 1.24（2.0 移除 CRI v1alpha2）、containerd 1.x 不能配 K8s ≥ 1.36（kubelet 移除 v1.y 支持）。runc/CNI/nerdctl 跟随 containerd 生态发布、无独立 K8s 矩阵，仅做格式校验。校验结论会写进安装包计划、`offline-packages.yaml`（`component_compat_note`）并在终端展示。

例如：

```bash
CONTAINERD_VERSION=2.4.1 RUNC_VERSION=1.5.2 \
CNI_VERSION=v1.9.1 NERDCTL_VERSION=2.4.1 \
CALICO_VERSION=v3.33.1 go run k8s-offline-install.go
```

RPM 收集使用 `dnf --forcearch <目标架构> install --downloadonly`（fakeroot + 容器原生 repo 复制 + 动态 `--releasever`）；DEB 收集使用 `apt-rdepends` 计算依赖闭包，按 `pkg:arch=ver` 逐个下载目标架构包。节点包包含 chrony、bash-completion 和代理模式对应的系统包，避免完全离线时 playbook 再访问系统软件源。Ansible wheel 使用 `pip download` 多 `--platform` 标签收集。

### 4.1 kube-proxy 模式：向导选择 + 版本自动推荐

向导在选定 Kubernetes 版本后会询问 kube-proxy 模式：先提示「K8s vX.Y.Z 的 kube-proxy 自动推荐模式：xxx」及依据，回车即采纳推荐，也可改选另一种（如 v1.38.0 最新版仍选 `iptables`——官方同样支持）。选择的模式会同步影响三处：RPM/DEB 里打包的系统包（`iptables` 或 `nftables`）、`kube-proxy-config.yaml`、bundle 内 playbook 的 `kube_proxy_mode`。

不选择时按官方功能成熟度自动推荐，**不是简单跟随各版本默认的 iptables**：

| Kubernetes 版本 | 自动推荐 | 节点系统包 | 官方依据 |
|---|---|---|---|
| v1.25–v1.28 | `iptables` | `iptables` | 没有 nftables 后端，使用稳定模式 |
| v1.29–v1.30 | `iptables` | `iptables` | nftables 为 Alpha，不自动用于生产 |
| v1.31–v1.32 | `nftables` | `nftables` | nftables Beta、特性门控默认开启，官方文章称其为更佳模式 |
| v1.33–v1.35 | `nftables` | `nftables` | nftables 自 v1.33 GA，功能完整且适用于生产环境 |
| v1.36+ | `nftables` | `nftables` | 官方推荐 nftables；该分支包含此前未全部回移植的性能和扩展性修复 |

自动推荐为 `iptables` 的老版本（v1.30 及以前）不提供 nftables 选项；v1.31 起两种模式均可选。

配套 playbook 使用相同的版本规则，自动生成 `kubeadm-init.yaml`，通过 `kubeadm init --config` 写入 `KubeProxyConfiguration.mode`。安装包中的 `kube-proxy-config.yaml` 和 `offline-packages.yaml` 记录本次模式及依据。向导的选择会记入生成状态（`output/manifests/k8s-offline-install-state.yaml` 的 `kube_proxy_mode`），「沿用上次配置」和主菜单 `3` 补下载时自动带上。

**nftables 运行前提：所有节点 Linux 内核 >= 5.13、`nft --version` >= 1.0.1。** playbook 会在初始化前检查；Rocky/RHEL 8、麒麟 V10 等常见旧内核系统需要特别确认，不能只安装 `nftables` 包就直接运行。

非交互场景可通过 `KUBE_PROXY_MODE=iptables|nftables` 环境变量覆盖（优先级高于向导选择）；设为非法值或对老版本强制 `nftables` 会直接报错。部署端 bundle 内 playbook 的 `kube_proxy_mode` 已预填为字面量具体值，`k8s-offline-deploy.sh` 会与 `offline-packages.yaml` 严格核对。

官方依据：[kube-proxy 的 NFTables 模式](https://kubernetes.io/zh-cn/blog/2025/02/28/nftables-kube-proxy)、[虚拟 IP 和服务代理](https://kubernetes.io/zh-cn/docs/reference/networking/virtual-ips/)。

## 5. 完整使用流程

### 第一步：生成清单和安装包

```bash
go run k8s-offline-install.go
```

选择 `1`，输入架构、Kubernetes 版本、kube-proxy 模式（回车采纳自动推荐）、插件和 DaoCloud。生成清单后：

1. 选择客户节点的操作系统。
2. 核对组件版本和下载计划，在“是否现在下载以上 Ansible 完全离线安装包”后输入 `y`。

也可以稍后重新运行并选择 `3`。

### 第二步：检测并下载镜像

确保 Docker 已启动：

```bash
docker version
```

重新运行工具，选择 `2`，再选择与生成 TSV 时相同的加速源。全部镜像检测通过后，在以下提示中输入 `y`：

```text
是否现在开始使用本机 Docker 下载镜像并打包 [y/N]:
```

程序执行：

```text
docker pull --platform linux/<架构> <加速地址>
docker tag <加速地址> <原始镜像>
docker save -o <镜像tar> <原始镜像>
```

### 第三步：核对两个压缩包

以 Kubernetes `v1.37.4`、ARM64、Rocky 10 为例：

```text
output/archives/k8s-offline-packages-rocky10-v1.37.4-linux-arm64/
├── k8s-offline-packages-rocky10-v1.37.4-linux-arm64.tar.gz
├── k8s-offline-packages-rocky10-v1.37.4-linux-arm64.tar.gz.sha256
├── k8s-accelerated-images-linux-arm64.tar.gz
└── k8s-accelerated-images-linux-arm64.tar.gz.sha256
```

安装包和镜像的解压材料（打包中间产物）也放在同一版本归档目录内：

```text
output/archives/k8s-offline-packages-rocky10-v1.37.4-linux-arm64/
├── k8s-offline-packages-rocky10-v1.37.4-linux-arm64.tar.gz          ← 上传用
├── k8s-offline-packages-rocky10-v1.37.4-linux-arm64/                ← 打包材料（可删）
│   ├── containerd-2.4.1-linux-arm64.tar.gz
│   ├── runc.arm64
│   ├── cni-plugins-linux-arm64-v1.9.1.tgz
│   ├── containerd.service
│   ├── nerdctl-full-2.4.1-linux-arm64.tar.gz
│   ├── calico.yaml 或 kube-flannel.yml
│   ├── offline-packages.yaml       # 目标系统、代理模式、实际版本和下载地址
│   ├── kube-proxy-config.yaml      # 自动选择的 KubeProxyConfiguration 片段
│   ├── rpms/                       # 仅节点；DEB 系统则为 debs/
│   │   ├── repomd.xml.key
│   │   └── *.rpm                   # 含 iptables/nftables 及节点依赖
│   └── ansible-pip-pkgs/           # Ansible wheel（仅控制机 venv 安装用）
│       └── *.whl                   # Ansible 及全部 Python 依赖
├── k8s-accelerated-images-linux-arm64.tar.gz                        ← 上传用
└── k8s-accelerated-images-linux-arm64/                              ← 打包材料（可删）
    ├── images-master/
    └── images-node/
```

在对应的版本归档目录中校验两个压缩包：

```bash
cd output/archives/k8s-offline-packages-rocky10-v1.37.4-linux-arm64
sha256sum -c k8s-offline-packages-rocky10-v1.37.4-linux-arm64.tar.gz.sha256
sha256sum -c k8s-accelerated-images-linux-arm64.tar.gz.sha256
cd ../../..
```

macOS 同样先进入该版本归档目录，再执行 `shasum -a 256 -c <压缩包>.sha256`。

### 可复用整合包（推荐上传）

当镜像包和安装包都已生成，并且镜像包内的实际 Kubernetes 版本与安装包一致时，程序自动在对应版本归档目录额外生成：

```text
output/archives/k8s-offline-packages-<目标系统>-<K8s版本>-linux-<架构>/
├── k8s-offline-bundle-<K8s版本>-<目标系统>-<架构>.tar.gz
└── k8s-offline-bundle-<K8s版本>-<目标系统>-<架构>.tar.gz.sha256
```

例如 Kubernetes v1.38.0、Rocky 10、ARM64，bundle 生成后程序自动清理单独包和解压材料，同一目录最终只保留：

```text
output/archives/k8s-offline-packages-rocky10-v1.38.0-linux-arm64/
├── k8s-offline-bundle-1.38.0-rocky10-arm64.tar.gz          ← 上传服务器用
└── k8s-offline-bundle-1.38.0-rocky10-arm64.tar.gz.sha256
```

bundle 内部平铺包含两个单包及各自 SHA256，并内嵌 `k8s-offline-deploy.sh` 和全套离线版 `playbook/`（版本变量按本次离线包预填）——上传三个文件（bundle、`.sha256`、`k8s-offline-deploy.sh`）即可完成部署。镜像包实际版本与安装包不一致时不会生成 bundle，也不会误删单独包。后续遇到相同 Kubernetes 版本、目标系统和架构的环境，可直接复用对应 bundle；网络插件及组件版本以包内 `offline-packages.yaml` 和插件清单为准。bundle 本身也纳入同名覆盖确认。

**脚本或 playbook 修复后无需重新收集：**

```bash
go run k8s-offline-install.go --repack
```

`--repack` 从现有 bundle 解出两个单包（资源不动），嵌入**当前目录最新的** `k8s-offline-deploy.sh` 与 `playbook/`，重新打包并生成 SHA256。前提：在本项目目录内执行，且 `output/archives/` 下已有 bundle。改了 playbook 或部署脚本后用它刷新交付物，1GB 级资源包不用重新下载；单包内容（RPM、镜像）与原 bundle 完全一致。

### 服务器端一键脚本（推荐）

上传以下三个文件到控制机的任意目录（路径自定，下文以「上传目录」代称），三者放同一目录：

- `k8s-offline-bundle-*.tar.gz`（本次整合包）
- `k8s-offline-bundle-*.tar.gz.sha256`
- `k8s-offline-deploy.sh`

无需手工解压 bundle：脚本自动校验整合包，临时解出内部两个单包和 playbook 使用，结束清理临时目录；如果已经手工解开（bundle 内含 `k8s-offline-deploy.sh` 和 `playbook/`），也能直接使用两个单包。**同一目录里整合包与单包同时存在时，脚本优先使用整合包**（内含本次打包时的最新 playbook 与部署脚本），单包会被忽略并给出提示——这样可避免"资源是新的、playbook 却是旧版"的错配。

脚本自动检查**脚本所在目录**和**执行时当前目录**，支持其中的 `archives/` 子目录，以及下一级 `k8s-offline-packages-*-linux-*` 版本归档目录。在 `archives/<版本归档目录>/` 中找到压缩包时，部署目录是 `archives/` 的上级，资源解压到该部署目录的 `k8s-pkgs/`，机器清单也生成在这里，不会混入压缩包目录。上传 bundle 时无需手工解开，脚本会校验整合包、临时读取并校验内部两个单包，结束后清理临时目录；如果已经手工解开，也能直接使用两个单包。也可用 `K8S_OFFLINE_DIR=/实际目录` 显式指定查找起点。

第一次执行只做准备，不会部署集群。**控制机本身不需要 root**：用对上传目录有写权限的普通用户运行即可，Ansible 也安装在该目录的虚拟环境中；只有确实需要校正控制机系统时间时才会调用本机 sudo。

```bash
# 进入上传目录（任意路径均可）后执行
bash k8s-offline-deploy.sh
```

推荐使用 Bash。Ubuntu/Debian 的 `/bin/sh` 通常是 `dash`，不支持 `pipefail`；脚本入口已做兼容，即使执行 `sh k8s-offline-deploy.sh` 也会自动切换到 Bash，并原样保留 `--deploy`、`-K` 等参数。若系统完全没有 Bash，会在执行任何部署操作前明确报错。

脚本依次执行：SHA256 校验（上传了 `.sha256` 时）、安装包/镜像包版本核对、解压、准备 Ansible（详见下文）、生成 `inventory.ini`。如果发现安装包和镜像包的 Kubernetes 版本不同，会直接停止，不会混用。

**机器清单需要手工填写。** 编辑脚本生成的 `inventory.ini`，替换示例 IP 和主机名、按实际节点增删行，并删除 `CHANGE_ME` 标记：

```ini
[k8s_master]
k8s-master01 ansible_host=192.168.10.10

[k8s_nodes]
k8s-node01 ansible_host=192.168.10.11
k8s-node02 ansible_host=192.168.10.12

[k8s_cluster:children]
k8s_master
k8s_nodes

[k8s_cluster:vars]
# 生产环境推荐普通用户密钥 SSH + sudo，不需要允许 root 远程登录。
# 改成节点上实际存在的部署账号；所有节点也可分别在主机行设置 ansible_user。
ansible_user=ops
ansible_become_method=sudo
ansible_become_user=root
ansible_ssh_private_key_file=~/.ssh/id_ed25519
```

- **NOPASSWD sudo**：直接执行 `bash k8s-offline-deploy.sh --deploy`。
- **需要密码的 sudo**：执行 `bash k8s-offline-deploy.sh --deploy --ask-become-pass`（简写 `-K`），按提示输入提权密码；卸载同样支持 `--uninstall -K`。提权预检和正式 playbook 是独立的 Ansible 进程，可能分别提示输入密码。该参数只处理节点 sudo 密码，不代替 SSH 认证，SSH 仍推荐密钥。
- **root 直连**：设置 `ansible_user=root` 仍兼容；不配置 `ansible_user` 时 Ansible 默认使用控制机当前用户名连接。所有安装/卸载 play 已声明 `become: true`，root 下重复提权无副作用。
- 部署脚本会在修改节点前依次检查 SSH 连通性和所有节点的 root/sudo 提权能力，sudoers 未授权、密码缺失或提权失败会直接停止，不会等到安装中途才报错。不要把 sudo 密码明文写进 `inventory.ini`；如使用密码管理，应交给 Ansible Vault。

同时核对 `group_vars/all.yml`：`offline_mode: true`，Kubernetes、pause、containerd、runc、CNI、nerdctl 和代理模式必须与本次离线包一致。脚本只检查，不会改写该配置。检测到已有 `k8s-pkgs/` 或 `inventory.ini` 时会询问是否覆盖：输入 `y` 使用本次压缩包或新模板替换，并保留带时间戳的 `.backup.*` 备份；直接回车或输入 `n` 则保留原文件。保留的资源版本或内容与本次压缩包不一致时仍会停止，避免混用。

**首次执行不会误报覆盖确认。** 整合包内嵌 `playbook/inventory.ini` 模板，脚本在清单缺失时先同步该模板，随后直接使用，不再把它当成"用户已有清单"弹覆盖确认；只有部署目录里确实存在历史 `inventory.ini`（你自己手改过的）才会询问。

**离线时钟自动校正（内网无 NTP）。** kubeadm 签发的证书默认有效期 1 年，时钟偏差过大会导致证书"尚未生效/已过期"、etcd 租约与 token 校验异常，集群起不来。内网机器没有 NTP 可用，因此脚本以**离线包自身的时间戳**（打包/上传时保留的 mtime，取脚本、整合包/单包、已解压 `offline-packages.yaml` 的最大值）为参考：

- **控制机校时**：主流程最开始执行。本机时间比参考时间慢超过容忍值（默认 60 秒）时给出警告并校正——交互终端会询问 `[Y/n]`，非交互场景下偏差 ≥1 天自动校正、不足 1 天只警告不擅自改时间。校正优先用 `timedatectl set-time`（并先 `set-ntp false` 防止被错误时间源拉回），回退 `date -s`；无 root/sudo 时直接报错并给出手动命令。
- **节点时钟一致性**：`--deploy` 时在 SSH 连通性检查之后、playbook 之前，用 `ansible all -m shell -a 'date +%s'` 采集各节点时间，偏差超限的节点统一校正为控制机时间（`date -s` + `-b` become），校正后复查一次；仍不一致则停止部署并列出节点，避免带着时钟偏差装集群。
- **解压刷屏过滤**：本机时间早于压缩包内文件时间戳时，GNU tar 会逐文件打印 `is N s in the future`；脚本过滤这类输出，汇总成一条时钟偏差警告，其余真实解压错误照常输出，退出码不变。
- **可调项**：`K8S_OFFLINE_CLOCK_TOLERANCE=秒`（默认 60）；`K8S_OFFLINE_SKIP_TIME_SYNC=1` 完全跳过（不建议）。

**playbook 层同样自愈。** `01-prepare.yml` 开头会采集控制机时间戳、关闭 NTP/chrony（离线环境 chronyd 只会把校正后的时间反复拉回），并把偏差超过 60 秒的节点校正为控制机时间；因此即使不经过部署脚本直接跑 playbook，时钟也不会再拖垮后续步骤。

**离线本地 RPM 安装加固（`offline_rpm_install_cmd`，01/03 两个 play 共用）。** 针对实测踩到的两类失败：

- **GPG 公钥导入失败**（`Policy rejects ...: No binding signature at time`）：根因是系统时间不准，时钟校正后即可正常；为防万一，导入失败时自动降级为 `--nogpgcheck` 并打印警告，不再让整个安装卡死。
- **dnf 报 "The operation would result in removing the following protected packages: systemd, systemd-udev"**：离线包里的 systemd/kernel 系 RPM 与节点已装版本冲突，dnf 因受保护包机制整体拒绝。现在安装前按包名跳过 `systemd*`、`kernel*`，其余照常安装。
- 同时加 `--disablerepo='*'` 彻底不访问网络（避免元数据超时拖慢），仍有冲突时用 `--skip-broken` 兜底重试一次。

**DEB 完全离线安装加固。** Ubuntu 22.04 的 APT 2.4 使用 `--no-download` 安装带依赖闭包的本地 DEB 时，实测可能误报 `Unable to fetch some archives` 或 `Pathname to install is not absolute`。01 号 play 已改为给本次 APT 单独指定空 `sourcelist` 和 `sourceparts`，彻底禁用远程仓库，只安装显式传入的本地 DEB；`APT::Get::List-Cleanup=0` 保留节点原有索引缓存。使用当前 86 个 DEB 在 Ubuntu 22.04 ARM64 容器完成了新旧命令对照：旧命令复现失败，新命令显示 `Need to get 0 B` 并安装成功；`dash` 下第二遍执行时 83 个同版本包和 3 个基础系统包全部跳过，不再调用 APT。

配置完成后正式部署：

```bash
bash k8s-offline-deploy.sh --deploy
```

该模式先检查 playbook 和配置，再依次执行 `ansible all -m ping`、所有节点 root/sudo 提权检查、`ansible-playbook --syntax-check` 和正式 `ansible-playbook`。控制机与 master 分离时，部署结束后的 `kubectl` 检查应在 master 上执行。普通 sudo 用户应显式指定管理员凭证，不依赖 `/root/.kube/config` 或 sudo 对 HOME 的处理；root 用户可省略命令前的 `sudo`：

```bash
sudo kubectl --kubeconfig /etc/kubernetes/admin.conf get nodes -o wide
sudo kubectl --kubeconfig /etc/kubernetes/admin.conf get pods -A
```

**重复执行 `--deploy` 不会重新解压整合包。** 脚本检测到 `k8s-pkgs/`（含 `offline-packages.yaml`）、`inventory.ini` 和 playbook 都已就位且版本与本次压缩包一致时，直接跳过 SHA256 校验和 1GB 级解包，秒级进入部署检查。资源或版本不匹配时才回退到完整准备流程。

### 第四步：上传到客户控制机并解压（手动方式）

不使用上述脚本时，按下面的手动步骤执行：

```bash
mkdir -p k8s-ansible/k8s-pkgs

tar -xzf k8s-offline-packages-rocky10-v1.37.4-linux-arm64.tar.gz \
  -C k8s-ansible/k8s-pkgs/
tar -xzf k8s-accelerated-images-linux-arm64.tar.gz \
  -C k8s-ansible/k8s-pkgs/
```

最终应看到：

```text
k8s-ansible/k8s-pkgs/
├── containerd-*.tar.gz
├── runc.*
├── cni-plugins-*.tgz
├── containerd.service
├── nerdctl-full-*.tar.gz
├── calico.yaml 或 kube-flannel.yml
├── rpms/ 或 debs/                 # 只分发到节点
├── ansible-pip-pkgs/              # 只留在控制机（venv 离线安装用）
├── kube-proxy-config.yaml
├── images-master/
└── images-node/
```

### 第五步：控制机 Ansible 准备（一键脚本自动完成）

`k8s-offline-deploy.sh` 在准备阶段自动执行，顺序为：

1. **已有 Ansible**：版本 >= 2.12（playbook 语法要求）时直接复用系统实例。
2. **没有或版本过低**：在 `WORK_DIR/k8s-ansible-venv` 创建 Python 虚拟环境，用包内 `ansible-pip-pkgs/` 离线安装：

```bash
python3 -m venv --without-pip k8s-ansible-venv
PIP_WHL="$(find k8s-pkgs/ansible-pip-pkgs -maxdepth 1 -name 'pip-*-py3-none-any.whl' | head -1)"
k8s-ansible-venv/bin/python "$PIP_WHL/pip" \
  install --no-index --find-links=k8s-pkgs/ansible-pip-pkgs pip
k8s-ansible-venv/bin/pip install --no-index \
  --find-links=k8s-pkgs/ansible-pip-pkgs ansible
```

**为什么用 `--without-pip` + pip wheel 引导**：Ubuntu/Debian 控制机默认未装 `python3-venv`（ensurepip 缺失），直接 `python3 -m venv` 创建必失败，离线环境又无法补装。`--without-pip` 不依赖 ensurepip，pip 用包内自带的 pip wheel 引导（pip 官方 zipapp 执行方式），RedHat 与 Debian 控制机走同一条路径，**控制机只需预装 python3 本体，无需 python3-venv/python3-pip**。

`--no-index` 禁用网络索引，`--find-links` 指向本地 wheel 目录；依赖解析全部由 pip 在本地完成，不产生系统级包冲突，ansible 命令位于虚拟环境 `bin/` 下。后续 playbook 通过脚本封装的入口自动指向该实例。手动方式部署时按同样步骤在控制机执行即可，不要把 `ansible-pip-pkgs/` 分发到 master/node。

### 第六步：执行 Ansible 完全离线安装

在 `group_vars/all.yml` 设置：

```yaml
offline_mode: true
k8s_version: "v1.37.4"
k8s_minor: "1.37"
kube_proxy_mode: "nftables"   # 部署 bundle 里已预填为收集时确定的字面量值
kubeadm_config_api_version: "v1beta4"
pause_version: "3.10.2"  # 示例；以本次生成的 output/manifests/k8s-offline-install.md 为准
```

同时核对 `containerd_version`、`runc_version`、`cni_plugins_version`、`nerdctl_version` 与安装包中的 `offline-packages.yaml` 一致。通过 bundle 部署时 `kube_proxy_mode` / `kubeadm_config_api_version` 已按收集时用户的选择预填为具体值，`k8s-offline-deploy.sh` 会与 `offline-packages.yaml` 核对，正常无需改动；仅在手动换模式时同步修改两处。playbook 通过 `kubeadm init --config` 应用模式。

然后按配套离线笔记完成以下改造：

- 02：跳过公网下载，从 `k8s-pkgs/` 分发二进制和插件 YAML。
- 03：RPM/DEB 全部使用本地包安装，跳过在线仓库配置和版本查询。
- 04：master 初始化前导入 `images-master`。
- 05：node 在 `joined` 状态注册之后、`kubeadm join` 之前导入 `images-node`。
- 01：chrony 使用本地 RPM/DEB 安装；bash-completion 同样不得再走在线源。
- Calico：02 分发 `calico.yaml`，04 应用 Calico 清单并校验 Pod 网段，不再引用 `kube-flannel.yml`。

配套说明：上级目录的 `k8s离线安装资源清单与Ansible离线部署-v1.37.md`。

最后执行：

```bash
ansible all -i inventory.ini -m ping -e ansible_become=false
ansible all -i inventory.ini -b -m shell -a 'test "$(id -u)" -eq 0'
ansible-playbook -i inventory.ini site.yml --syntax-check
ansible-playbook -i inventory.ini site.yml
# sudo 需要密码时，给提权检查命令和正式 playbook 加 --ask-become-pass（-K）
```

### 离线部署自愈与加固项（保证一次执行通过）

playbook 与部署脚本已内置以下自愈逻辑，离线环境无需人工介入：

| 环节 | 加固内容 |
| --- | --- |
| 节点时钟 | 01 最先用控制机时间校正各节点（偏差 >60s 才改，>120s 直接失败），并关闭 NTP/chrony 防止时间被拉回；控制机时间用 `lookup('pipe')` 取值，不依赖 `run_once` 结果广播 |
| 本地 RPM 安装 | 01/03 共用 `offline_rpm_install_cmd`：公钥导入失败（时间不准导致 `No binding signature at time`）自动降级 `--nogpgcheck`；按包名跳过 `systemd*`/`kernel*` 避开 dnf 受保护包整体拒绝；`--disablerepo='*'` 彻底不联网；仍冲突时 `--skip-broken` 兜底 |
| SELinux | `selinux_mode` 支持 `permissive`/`disabled`（kubeadm 只要求不得为 enforcing），当前会话由 `setenforce 0` 兜底，写入 `/etc/selinux/config` 持久化 |
| Pod 网段 | 04 分发插件清单后**自动改写**为 `pod_cidr`：calico 取消 `CALICO_IPV4POOL_CIDR` 注释并替换、flannel 替换 `net-conf.json` 的 `Network`，改写后再精确校验。离线包内是未改动的官方清单（calico 默认 192.168.0.0/16 且为注释状态），不自动改写会直接校验失败或 Pod 拿不到地址 |
| containerd 配置 | 每次用 `containerd config default` **重新生成**再改写 `SystemdCgroup` 与 `sandbox_image`（存在则 sed 原地替换、不存在则按行号插入到正确段），逐项校验；不用 `lineinfile`（匹配不到时会追加到文件末尾，落进错误的 TOML 子表造成"看着改了、实际没生效"） |
| kubectl 凭证 | 04、05 两个 play 均在 play 级指定 `KUBECONFIG=/etc/kubernetes/admin.conf`，避免 `init` 后 `/root/.kube/config` 尚未就绪时 kubectl 回退 `localhost:8080`，也避免 join/最终验证连到残留的旧集群配置 |
| 镜像就位校验 | 04/05 在导入镜像前先断言 tar 数量 > 0，缺失立即失败并给出排查方向，不让 `kubeadm init/join` 卡在拉镜像 |
| 整合包优先 | 部署目录里同时存在整合包与两个单包时**优先使用整合包**（内含最新 playbook 与部署脚本），单包忽略并提示；避免"资源是新的、playbook 是旧版" |
| 镜像收集 | 单镜像 pull 失败自动重试（4 次，5s/15s/30s 退避）、失败不中断整轮、`.part` + rename 原子落盘、staging 断点续跑，已导出的镜像自动跳过 |

### 重复执行（幂等）行为

整条 `site.yml` 可以在**全新机器**和**已装好的集群**上反复执行。已做过的步骤会跳过或明确提示，
不会扰动正在运行的集群；状态被破坏（镜像丢失、containerd 重装、配置被改坏）时能自愈。

| 环节 | 重复执行时的行为 |
| --- | --- |
| 节点时钟 | 已入群节点（存在 `/etc/kubernetes/kubelet.conf`）**不校正时间、也不做 120s 硬校验**，只打印偏差——跳变系统时间会让运行中集群的证书校验、token 有效期、日志时间戳全部错乱。未入群节点照旧校正 + 严格校验 |
| 本地 RPM | 逐个包比对完整 NEVRA，同版本已装的直接不传给 dnf；全部已装时**连 dnf 都不拉起**（脚本直接 `exit 0`，PLAY RECAP 显示 ok） |
| containerd 配置 | 每次重新生成配置，但记录改写前后 sha256 指纹：**内容没变就不重启 containerd**（无条件 restart 会杀掉所有容器）；服务文件被更新时仍会重启 |
| cgroup 驱动一致性 | 不看"本次配置是否变化"，而是按**运行期证据**判断：containerd 为 systemd 驱动时，`/sys/fs/cgroup` 下必须存在 `kubepods.slice`。一致 → 不重启 kubelet；不一致（包括上一轮跑成错配的集群）→ 重启 kubelet 并轮询校验 60 秒，未切换直接失败并打印 kubelet 状态/日志/配置 |
| 镜像 tar 分发 | 交给 `copy` 模块按 sha256 逐文件判断：内容一致 → ok（不重传）；文件缺失/被截断/版本变化 → 传输。早期"按数量比较"的守卫已废弃（数量相同但文件不同时不会修复） |
| 镜像导入 | 用「tar sha256 + 导入后 k8s.io 镜像数量」双保险跳过：tar 变了、或 containerd 被重装/镜像被清空（数量回落）、或标记文件缺失/损坏 → **一律重新导入**，任何不确定都走"重做"，绝不误跳过 |
| kubeadm init / join | 以 `/etc/kubernetes/admin.conf`、`/etc/kubernetes/kubelet.conf` 为幂等守卫，已初始化/已加入则跳过 |
| calico 清单改写 | 改写前后比对 md5，内容未变则报 ok 而不是每次都 changed |
| 节点就绪等待 | 轮询逻辑放进脚本内部：成功时明确打印"全部 N 个节点已 Ready"，失败时打印节点详情 + 未 Ready 节点 `describe` + kube-system Pod；不再刷 `FAILED - RETRYING` |

### 完全卸载（不恢复虚拟机快照，重新验证一次完整安装）

```bash
bash k8s-offline-deploy.sh --uninstall
# 等价于：cd 部署目录 && ansible-playbook -i inventory.ini uninstall.yml
```

`playbook/uninstall.yml` → `playbook/plays/99-uninstall.yml`（24 个任务）会撤销 `site.yml` 做过的全部操作：

| 阶段 | 内容 |
| --- | --- |
| 集群状态 | `kubeadm reset -f`（停止 kubelet、删除 `/etc/kubernetes`、`/var/lib/kubelet`、`/var/lib/etcd`、`/etc/cni/net.d`，并只清理 KUBE-/CNI- 前缀的 iptables 链，保留用户自有规则） |
| 服务 | 停止并禁用 `kubelet`、`containerd` |
| 网络 | 删除 CNI 遗留网卡（`cali*`、`tunl0`、`vxlan.calico`、`flannel*`、`cni0`）；兜底清理 KUBE-/CNI-/CALICO- 前缀的 iptables 链与跳转规则、清空 ipvs |
| 软件包 | 卸载 `kubelet` / `kubeadm` / `kubectl` / `kubernetes-cni` / `cri-tools`（`dnf remove` 失败时降级 `rpm -e --nodeps`，卸载后逐包复核，仍残留则该节点判定失败） |
| 运行时文件 | 删除 containerd / ctr / nerdctl / buildkit / runc / CNI 插件二进制（按**家族前缀**匹配 `/usr/local/bin`、`/usr/local/sbin` 下全部文件，覆盖版本漂移）、`/etc/crictl.yaml`、`/etc/containerd`、`/opt/cni`、`/usr/local/libexec/cni`、`/usr/local/share/doc/nerdctl*`。**删除前先用 `rpm -qf` 确认文件不属于任何系统包，属于系统包的一律保留**；目录级清理会遍历整棵树确认无任何 rpm 拥有的文件才删 |
| systemd 单元 | 按 systemd 的**四个搜索路径**逐个清理 `containerd` / `containerd-shim` / `buildkit` / `buildkitd` / `stargz-snapshotter` / `kubelet` 的 `.service` 与 `.service.d` drop-in 目录，以及 `*.wants/` 下的开机自启软链；末尾清掉 nerdctl-full 留下的空 `/usr/local/lib/systemd`。**必须覆盖 `/usr/local/lib/systemd/system`**：nerdctl-full 完整包自带 `lib/systemd/system/{containerd,buildkit,stargz-snapshotter}.service`，02 解压到 `/usr/local` 后落在该目录，而它在 systemd 搜索路径内且优先级高于 `/usr/lib/systemd/system`——只删 `/usr/lib` 那份，`systemctl cat containerd.service` 仍会解析成功 |
| 数据目录 | `/var/lib/{containerd,kubelet,etcd,nerdctl,buildkit,cni,dockershim,calico}`、`/run/containerd`、`/etc/cni/net.d`、`/etc/kubernetes`，随后 `systemctl daemon-reload` |
| 配置还原 | `/etc/hosts` 的集群解析块、`/etc/fstab` 的 swap 行（按 fstab 第 3 字段精确还原，只还原被 01 注释掉的行，用户原本就注释的保持注释）并 `swapon -a`、`/etc/modules-load.d/k8s.conf`、`/etc/sysctl.d/k8s.conf`、`/root/.kube`、`/root/.bashrc` 的 kubectl 补全块、k8s 仓库配置 |
| 中转目录 | 删除节点上的 `{{ download_dir }}`（`/tmp/k8s-install`） |
| 收尾核对 | 打印卸载前后现状对照，并做**残留检查**：关键路径、二进制、服务单元任一残留即判定该节点卸载失败并列出残留项。服务单元用 `systemctl cat` 做**语义检查**（四个搜索路径里任一有文件都会命中），命中时打印 `systemctl cat` 的来源文件注释行，便于定位到底哪份没删掉 |

> 卸载**全程无交互确认**：准备阶段只做「定位压缩包 → 从整合包同步 playbook → 装 Ansible」，不覆盖 `k8s-pkgs`、不重建 `inventory.ini`、不校正任何时钟。
>
> 整合包只读取**部署脚本与 `playbook/`**（用 `tar --exclude` 跳过约 1GB 的安装包与镜像包，不做 sha256 校验）——卸载全程不读这两个资源包，整包解压是白等。gzip 流不可随机寻址，所以仍需把整个压缩流读完（CPU 解压、不落盘），省掉的是 1GB 磁盘写入、1GB 临时空间和一遍全量 sha256。已解压过的部署目录可以直接复用 `inventory.ini`。

设计约束：

- **可重复执行**：每一步先判断再动手，已清理过的节点再跑一遍不会报错。
- **失败不阻断其它节点**（`any_errors_fatal: false`）：卸载要尽量把每台都清干净，一台出问题不能挡住其它台；最后由残留检查逐台报告。
- **不切断 Ansible 自身的连接**：全程不启用防火墙、不执行 `setenforce 1`。

行为开关（`playbook/group_vars/all.yml`）：

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `uninstall_remove_system_pkgs` | `false` | 是否连同离线包安装的系统包（nftables / chrony / bash-completion 等）一起卸载。`true` 时环境更接近"全新机器"、能完整验证 RPM 安装分支，但 `dnf remove` 可能连带卸载依赖它们的组件（例如卸载 nftables 会连带卸载 firewalld），只在测试虚拟机上开启 |
| `uninstall_selinux_mode` | `enforcing` | `/etc/selinux/config` 写回什么值（01 安装时按 `selinux_mode` 写入）。需重启节点才彻底生效 |
| `uninstall_restore_firewall` | `false` | 是否恢复 firewalld / ufw。默认不恢复：恢复防火墙有把 Ansible 自己的 SSH 连接切断的风险，会让卸载中断在半路、节点停在半清理状态。卸载完成后手动 `systemctl enable --now firewalld` 即可 |

无法撤销、需要人工知悉的三项：

- **主机名**：01 按 inventory 设置过，原始主机名无记录，卸载不还原（重装会再设一次）。
- **系统时间**：01 校正过节点时间，时间本身无法"撤销"。
- **SELinux 运行态**：配置已写回，但卸载过程不执行 `setenforce 1`，需重启节点才彻底生效。

## 6. 加速源与 UCloud 凭据

加速源优先级：**DaoCloud / gh-proxy（免费匿名，双保险）为主力，UCloud 为最终备选**（需要 AK/SK、目标仓库名配置，且仅支持 AMD64；ARM64 目标全程不可见）。

### 6.1 容器镜像加速（向导中选择）

`image-acceleration.yaml` 示例：

```yaml
image_acceleration:
  daocloud:
    enabled: true
    acceleration_domain: "m.daocloud.io"
  ghproxy:
    # gh-proxy.org 免费公益加速：前缀代理模式（与 DaoCloud 同构）
    # 地址固定为 gh-proxy.org/docker/<原始镜像>，无需凭据
    enabled: true
    acceleration_domain: "gh-proxy.org"
  ucloud:
    enabled: true
    acceleration_domain: "uhub.service.ucloud.cn"
    target_repository: "996.icu"
    public_key: "${UCLOUD_PUBLIC_KEY}"
    private_key: "${UCLOUD_PRIVATE_KEY}"
    # project_id: "org-xxx"
```

多个平台可同时启用，表示出现在运行时菜单；每次选择一个。全部关闭时只生成原始镜像清单，选项 2 不可用，但安装包收集不受影响。

DaoCloud 和 gh-proxy 不需要凭据。gh-proxy 的 `acceleration_domain` 固定为 `gh-proxy.org`（gh-proxy.com 与 gh-proxy.org 为同一服务，容器镜像代理统一走 org 域名），改写成其他值会直接报错。UCloud 的每个变量按以下顺序读取：

1. 当前目录 `.env`。
2. 系统环境变量。
3. 直接解析 `~/.zshrc.local`。

真实 AK/SK 不得写入 YAML、Markdown、TSV 或提交 Git。

### 6.2 GitHub 文件下载加速（自动，无需选择）

安装包里的 containerd、runc、CNI、nerdctl、containerd.service 和插件 YAML 都托管在 GitHub（`github.com` / `raw.githubusercontent.com`），国内直连常年超时或中途停滞。**所有 GitHub 域名统一"先走 gh-proxy、失败再回退官方直连"**，不需要在向导里选择，下载时自动生效：

| 场景 | 行为 |
|---|---|
| 首选 | `https://gh-proxy.org/<原始 GitHub 地址>`（前缀代理，实测支持 Range 断点续传） |
| 加速源不可用 | 连续 3 轮零进展即换源，回退官方直连地址继续下载 |
| 加速源返回 404 | 换官方直连再确认一次；两边都 404 才判定文件不存在 |
| 加速源返回 HTML 错误页 | 判为源不可用（release 附件与 raw 文件正常只会是 `application/octet-stream` / `text/plain`），立即换源 |
| 非 GitHub 域名 | `dl.k8s.io`、`pkgs.k8s.io`、`docs.tigera.io` 等不代理，保持原地址 |

`.part` 断点文件在两个源之间共用：gh-proxy 与官方直连提供的是同一个文件，且两边都支持 Range，换源续传不会串数据。

环境变量 `GH_PROXY_PREFIX` 可覆盖默认前缀 `https://gh-proxy.org/`；设为空字符串或 `off` 表示禁用加速（只用官方直连）：

```bash
# 换用其他前缀代理
GH_PROXY_PREFIX=https://your-mirror.example.com/ go run k8s-offline-install.go
# 完全禁用加速
GH_PROXY_PREFIX=off go run k8s-offline-install.go
```

## 7. 前置条件与验证

- Go 1.21 或更高版本。
- 本机 Docker 已启动。收集容器以本机原生架构运行，无需 qemu/跨平台模拟；任意架构机器可收集任意目标架构的离线包。
- 能访问 GitHub（或 gh-proxy 加速站）、Kubernetes 仓库、所选系统软件源和镜像加速站。
- 磁盘空间需同时容纳下载文件、镜像 tar 和压缩包。
- GitHub 大文件下载内置断点续传：下载中断后重新运行，从 `.part` 文件断点继续，不重头下载；已完成的文件自动跳过。慢速代理下以连续 60 秒无数据判定停滞并自动续传（每个下载源最多 10 轮），无总时长限制。

修改源码后可执行静态检查和运行验证：

```bash
go vet ./...
go run k8s-offline-install.go
```

`go run` 会完成编译但不留下二进制，可检查菜单和配置复用。真实 Docker 下载、镜像 manifest 架构和客户侧 Ansible 部署仍需在联网收集机及目标环境验证。
