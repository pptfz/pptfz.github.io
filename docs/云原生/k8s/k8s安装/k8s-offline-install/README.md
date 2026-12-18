# Kubernetes 完全离线资源收集工具（Ansible 配套）

一个 Go 入口收集现有 Ansible playbook 所需的两类资源：

1. **安装包**：节点所需的 containerd、runc、CNI、nerdctl、containerd.service、Flannel/Calico 清单、kubeadm/kubelet/kubectl、kubernetes-cni、cri-tools、chrony、bash-completion、按版本自动选择的 kube-proxy 用户态工具及 RPM/DEB 依赖；另含 `ansible-pip-pkgs/`（Ansible wheel 离线包，仅控制机使用，通过 Python 虚拟环境安装，不污染系统环境）。
2. **容器镜像**：Kubernetes 控制平面、kube-proxy、pause 和所选网络插件镜像，按 master/node 分包。

两类资源的 `.tar.gz` 和 SHA256 统一在 `output/archives/` 生成，上传到客户控制机后解压到同一个 `k8s-ansible/k8s-pkgs/`，再运行现有 Ansible 离线 playbook。

> 默认镜像加速源为 **DaoCloud**（免费，支持 AMD64/ARM64），备选 UCloud（需要 AK/SK，当前实测仅支持 AMD64）。本工具只负责基础 Kubernetes 集群的资源收集和打包，不包含 Ingress、存储、监控、日志或中间件，也不直接执行 Kubernetes 安装。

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
3. 网络插件：Flannel 或 Calico。
4. 镜像加速源：DaoCloud 或 UCloud。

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
- DaoCloud 通过标准 Registry manifest 和匿名 Bearer Token 检查目标架构是否真实存在，不只是检查 tag。
- UCloud 通过 `GetImageTag` 检查 tag，并在 API 调用前阻止 ARM64。
- 全部检测通过后，输入 `y` 才会调用本机 Docker 下载、恢复原始镜像名并按 master/node 打包。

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

例如：

```bash
CONTAINERD_VERSION=2.4.1 RUNC_VERSION=1.5.2 \
CNI_VERSION=v1.9.1 NERDCTL_VERSION=2.4.1 \
CALICO_VERSION=v3.33.1 go run k8s-offline-install.go
```

RPM 收集使用 `dnf --forcearch <目标架构> install --downloadonly`（fakeroot + 容器原生 repo 复制 + 动态 `--releasever`）；DEB 收集使用 `apt-rdepends` 计算依赖闭包，按 `pkg:arch=ver` 逐个下载目标架构包。节点包包含 chrony、bash-completion 和代理模式对应的系统包，避免完全离线时 playbook 再访问系统软件源。Ansible wheel 使用 `pip download` 多 `--platform` 标签收集。

### 4.1 kube-proxy 自动模式

工具根据官方功能成熟度和推荐自动选择，**不是简单跟随各版本默认的 iptables**：

| Kubernetes 版本 | 自动模式 | 节点系统包 | 官方依据 |
|---|---|---|---|
| v1.25–v1.28 | `iptables` | `iptables` | 没有 nftables 后端，使用稳定模式 |
| v1.29–v1.30 | `iptables` | `iptables` | nftables 为 Alpha，不自动用于生产 |
| v1.31–v1.32 | `nftables` | `nftables` | nftables Beta、特性门控默认开启，官方文章称其为更佳模式 |
| v1.33–v1.35 | `nftables` | `nftables` | nftables 自 v1.33 GA，功能完整且适用于生产环境 |
| v1.36+ | `nftables` | `nftables` | 官方推荐 nftables；该分支包含此前未全部回移植的性能和扩展性修复 |

配套 playbook 使用相同的版本规则，自动生成 `kubeadm-init.yaml`，通过 `kubeadm init --config` 写入 `KubeProxyConfiguration.mode`。安装包中的 `kube-proxy-config.yaml` 和 `offline-packages.yaml` 记录本次模式及依据。

**nftables 运行前提：所有节点 Linux 内核 >= 5.13、`nft --version` >= 1.0.1。** playbook 会在初始化前检查；Rocky/RHEL 8、麒麟 V10 等常见旧内核系统需要特别确认，不能只安装 `nftables` 包就直接运行。

可通过 `KUBE_PROXY_MODE=iptables|nftables` 显式覆盖，默认 `auto`；其他模式会直接报错。手动覆盖时，Ansible `group_vars/all.yml` 的 `kube_proxy_mode` 也要改成相同值。

官方依据：[kube-proxy 的 NFTables 模式](https://kubernetes.io/zh-cn/blog/2025/02/28/nftables-kube-proxy)、[虚拟 IP 和服务代理](https://kubernetes.io/zh-cn/docs/reference/networking/virtual-ips/)。

## 5. 完整使用流程

### 第一步：生成清单和安装包

```bash
go run k8s-offline-install.go
```

选择 `1`，输入架构、Kubernetes 版本、插件和 DaoCloud。生成清单后：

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

### 服务器端一键脚本（推荐）

上传以下三个文件到控制机的任意目录（路径自定，下文以「上传目录」代称），三者放同一目录：

- `k8s-offline-bundle-*.tar.gz`（本次整合包）
- `k8s-offline-bundle-*.tar.gz.sha256`
- `k8s-offline-deploy.sh`

无需手工解压 bundle：脚本自动校验整合包，临时解出内部两个单包和 playbook 使用，结束清理临时目录；如果已经手工解开（bundle 内含 `k8s-offline-deploy.sh` 和 `playbook/`），也能直接使用两个单包。

脚本自动检查**脚本所在目录**和**执行时当前目录**，支持其中的 `archives/` 子目录，以及下一级 `k8s-offline-packages-*-linux-*` 版本归档目录。在 `archives/<版本归档目录>/` 中找到压缩包时，部署目录是 `archives/` 的上级，资源解压到该部署目录的 `k8s-pkgs/`，机器清单也生成在这里，不会混入压缩包目录。上传 bundle 时无需手工解开，脚本会校验整合包、临时读取并校验内部两个单包，结束后清理临时目录；如果已经手工解开，也能直接使用两个单包。也可用 `K8S_OFFLINE_DIR=/实际目录` 显式指定查找起点。

第一次执行只做准备，不会部署集群：

```bash
# 进入上传目录（任意路径均可）后执行
bash k8s-offline-deploy.sh
```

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
```

同时核对 `group_vars/all.yml`：`offline_mode: true`，Kubernetes、pause、containerd、runc、CNI、nerdctl 和代理模式必须与本次离线包一致。脚本只检查，不会改写该配置。检测到已有 `k8s-pkgs/` 或 `inventory.ini` 时会询问是否覆盖：输入 `y` 使用本次压缩包或新模板替换，并保留带时间戳的 `.backup.*` 备份；直接回车或输入 `n` 则保留原文件。保留的资源版本或内容与本次压缩包不一致时仍会停止，避免混用。

配置完成后正式部署：

```bash
bash k8s-offline-deploy.sh --deploy
```

该模式先检查 playbook 和配置，再依次执行 `ansible all -m ping`、`ansible-playbook --syntax-check` 和正式 `ansible-playbook`。控制机与 master 分离时，部署结束后的 `kubectl` 检查应在 master 上执行。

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
python3 -m venv k8s-ansible-venv
k8s-ansible-venv/bin/pip install --no-index \
  --find-links=k8s-pkgs/ansible-pip-pkgs ansible
```

`--no-index` 禁用网络索引，`--find-links` 指向本地 wheel 目录；依赖解析全部由 pip 在本地完成，不产生系统级包冲突，ansible 命令位于虚拟环境 `bin/` 下。后续 playbook 通过脚本封装的入口自动指向该实例。手动方式部署时按同样步骤在控制机执行即可，不要把 `ansible-pip-pkgs/` 分发到 master/node。

### 第六步：执行 Ansible 完全离线安装

在 `group_vars/all.yml` 设置：

```yaml
offline_mode: true
k8s_version: "v1.37.4"
k8s_minor: "1.37"
kube_proxy_mode: "{{ 'nftables' if k8s_minor is version('1.31', '>=') else 'iptables' }}"
kubeadm_config_api_version: "{{ 'v1beta4' if k8s_minor is version('1.31', '>=') else 'v1beta3' }}"
pause_version: "3.10.2"  # 示例；以本次生成的 output/manifests/k8s-offline-install.md 为准
```

同时核对 `containerd_version`、`runc_version`、`cni_plugins_version`、`nerdctl_version` 与安装包中的 `offline-packages.yaml` 一致。新版 playbook 会按 `k8s_minor` 自动计算 `kube_proxy_mode` 和 `kubeadm_config_api_version`，并通过 `kubeadm init --config` 应用；如果使用手动覆盖模式，必须同时核对 `kube_proxy_mode`。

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
ansible all -i inventory.ini -m ping
ansible-playbook -i inventory.ini site.yml --syntax-check
ansible-playbook -i inventory.ini site.yml
```

## 6. 加速源与 UCloud 凭据

`image-acceleration.yaml` 示例：

```yaml
image_acceleration:
  daocloud:
    enabled: true
    acceleration_domain: "m.daocloud.io"
  ucloud:
    enabled: true
    acceleration_domain: "uhub.service.ucloud.cn"
    target_repository: "996.icu"
    public_key: "${UCLOUD_PUBLIC_KEY}"
    private_key: "${UCLOUD_PRIVATE_KEY}"
    # project_id: "org-xxx"
```

多个平台可同时启用，表示出现在运行时菜单；每次选择一个。全部关闭时只生成原始镜像清单，选项 2 不可用，但安装包收集不受影响。

DaoCloud 不需要凭据。UCloud 的每个变量按以下顺序读取：

1. 当前目录 `.env`。
2. 系统环境变量。
3. 直接解析 `~/.zshrc.local`。

真实 AK/SK 不得写入 YAML、Markdown、TSV 或提交 Git。

## 7. 前置条件与验证

- Go 1.21 或更高版本。
- 本机 Docker 已启动。收集容器以本机原生架构运行，无需 qemu/跨平台模拟；任意架构机器可收集任意目标架构的离线包。
- 能访问 GitHub、Kubernetes 仓库、所选系统软件源和镜像加速站。
- 磁盘空间需同时容纳下载文件、镜像 tar 和压缩包。
- GitHub 大文件下载内置断点续传：下载中断后重新运行，从 `.part` 文件断点继续，不重头下载；已完成的文件自动跳过。慢速代理下以连续 120 秒无数据判定停滞并自动续传（最多 10 轮），无总时长限制。

修改源码后可执行静态检查和运行验证：

```bash
go vet ./...
go run k8s-offline-install.go
```

`go run` 会完成编译但不留下二进制，可检查菜单和配置复用。真实 Docker 下载、镜像 manifest 架构和客户侧 Ansible 部署仍需在联网收集机及目标环境验证。
