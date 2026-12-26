[toc]

# k8s 离线安装资源清单与 Ansible 离线部署（v1.37）

> 本文是[《使用Ansible一键部署k8s集群（v1.37）》](./使用Ansible一键部署k8s集群-v1.37.md)的**配套离线方案**：在完全无法访问公网的内网环境里，仍然用同一套 ansible playbook 完成部署。做法是——在一台能联网的机器上把**全部安装包和容器镜像提前收集好**，拷到控制机后切换 `offline_mode` 开关重跑 playbook。
>
> 核心回答三个问题：
>
> 1. **装某个 k8s 版本，怎么确定需要哪些镜像**（第 2 节，通用方法）
> 2. **怎么提前下载**，包括不同机器架构（第 4、5 节）
> 3. **ansible playbook 要改哪几处**才能离线跑（第 6 节，含镜像、安装包及系统包联网点）

## 1. 离线安装的整体思路

k8s 安装过程中会联网的东西只有两类：

| 类别 | 内容 | 原来在哪联网 | 离线做法 |
| ---- | ---- | ---------- | ------- |
| 安装包 | 节点的 containerd/runc/CNI/nerdctl、kubelet 三件套、iptables/nftables、插件 YAML；控制机的 Ansible/Python 包 | GitHub、pkgs.k8s.io、系统软件源 | 联网机下载好，放控制机 `k8s-pkgs/`；节点包由 playbook 分发，Ansible 包只在控制机本地安装 |
| 容器镜像 | 控制平面 7 个 + flannel 2 个（见 3.1 节） | registry.k8s.io、ghcr.io | 联网机 `ctr pull` 后 `ctr export` 成 tar，playbook 改为 `ctr -n k8s.io images import` 导入 |

流程：

```
联网收集机（安装 Go + Docker）
   │  go run k8s-offline-install.go（第 5.1 节）
   ▼
output/ 统一产物目录
   ├── archives/                         ← 按版本、系统和架构分目录保存压缩包及 SHA256
   │     └── k8s-offline-packages-<系统>-<K8s版本>-linux-<架构>/
   │           ├── k8s-offline-packages-<系统>-<K8s版本>-linux-<架构>.tar.gz（及 .sha256）
   │           │     └── containerd/runc/CNI/nerdctl + 插件 YAML + 节点 rpms/debs + 控制机 ansible-pip-pkgs
   │           ├── k8s-accelerated-images-linux-<架构>.tar.gz（及 .sha256）
   │           │     └── images-master/ + images-node/
   │           └── k8s-offline-bundle-<去v版本>-<系统>-<架构>.tar.gz（及 .sha256，两个单包齐全时）
   ├── manifests/                        ← MD、TSV 和状态 YAML
   ├── images/                           ← 镜像解压目录
   └── packages/                         ← 安装包解压目录
   │  scp / U 盘拷贝到控制机，解压到同一资源目录
   ▼
控制机 k8s-ansible/k8s-pkgs/        ← playbook 同目录
   │  group_vars 设 offline_mode: true
   ▼
ansible-playbook -i inventory.ini site.yml   ← 全程内网
```

## 2. 如何确定某个 k8s 版本需要哪些镜像（通用方法）

换任何一个 k8s 版本，都按下面的方法确定镜像清单，**不需要背、不需要猜**。

### 2.1 方法一：kubeadm config images list（最权威，一条命令）

只要机器上装了对应版本的 kubeadm（离线机装完三件套后也能跑，此命令**纯本地计算、不联网**）：

```bash
kubeadm config images list \
  --image-repository=registry.k8s.io \
  --kubernetes-version=v1.37.1
```

输出就是该版本初始化控制平面所需的全部镜像（7 个）：

```text
registry.k8s.io/kube-apiserver:v1.37.1
registry.k8s.io/kube-controller-manager:v1.37.1
registry.k8s.io/kube-scheduler:v1.37.1
registry.k8s.io/kube-proxy:v1.37.1
registry.k8s.io/coredns/coredns:v1.14.6
registry.k8s.io/pause:3.10.2
registry.k8s.io/etcd:3.7.0-0
```

原理：这些版本号是**写死在 kubeadm 源码里的常量**，`kubeadm config images list` 按你传入的版本号把清单算出来。

**换版本时这条命令是唯一要重跑的东西**。kubeadm 是单文件静态编译的二进制，从 dl.k8s.io 拿对应版本的文件丢到**任意一台 Linux 机器**即可运行——不需要安装、不依赖任何环境，跑完清单就可以删：

```bash
# URL 规律：https://dl.k8s.io/release/<版本>/bin/linux/<架构>/kubeadm
# 版本号以 https://dl.k8s.io/release/stable-1.34.txt 这类地址查询为准
curl -fLO https://dl.k8s.io/release/v1.34.13/bin/linux/amd64/kubeadm
chmod +x kubeadm
./kubeadm config images list --kubernetes-version=v1.34.13   # 本地计算，不联网
```

:::caution kubeadm 只有 Linux 二进制
dl.k8s.io 上 kubeadm **只发布 linux/amd64、linux/arm64**（kubectl 才有 darwin 版）。收集机是 Mac 时，把 linux/amd64 的 kubeadm 放进任意 Linux 虚拟机/容器里跑一次即可，或者用 2.2 节查源码常量的办法。
:::

### 2.2 方法二：查 kubeadm 源码常量（不装 kubeadm 时）

没装 kubeadm 又想知道具体版本时，直接看源码文件 [constants.go](https://github.com/kubernetes/kubernetes/blob/v1.37.1/cmd/kubeadm/app/constants/constants.go)（把 URL 里的 tag 换成你的版本）：

| 常量 | v1.37.1 的值 | 决定哪个镜像 |
| ---- | ----------- | ----------- |
| `DefaultEtcdVersion` | `3.7.0-0` | `registry.k8s.io/etcd:3.7.0-0` |
| `CoreDNSVersion` | `v1.14.6` | `registry.k8s.io/coredns/coredns:v1.14.6` |
| `PauseVersion` | `3.10.2` | `registry.k8s.io/pause:3.10.2` |

注意 CoreDNS 的路径是**双段**的 `coredns/coredns`（源码注释明确：官方镜像已从 `registry.k8s.io/coredns` 更名为 `registry.k8s.io/coredns/coredns`），写错会 ImagePullBackOff。

:::tip 实测对照：不同 k8s 版本，变的只有这三个 tag
两个版本从各自源码 constants.go 核实的常量值：

| k8s 版本 | etcd tag | coredns tag | pause tag |
| -------- | -------- | ----------- | --------- |
| v1.37.1 | `3.7.0-0` | `v1.14.6` | `3.10.2` |
| v1.34.13 | `3.6.5-0` | `v1.12.1` | `3.10.1` |

镜像清单的结构（7 + 2 个）完全一致，`kube-apiserver` 等 4 个组件镜像 tag 跟随 k8s 版本本身，其余就是这 3 个 tag 换掉。所以**换版本 = 换 6 个 tag**，用 2.1 节的 kubeadm 单二进制跑一遍清单即可全部确认，不用逐个查。
:::

### 2.3 方法三：读网络插件清单文件（kubeadm 不会告诉你的部分）

`kubeadm config images list` **只覆盖控制平面**，CNI 插件镜像不归它管。flannel 用哪些镜像直接从 [kube-flannel.yml](https://github.com/flannel-io/flannel/releases/download/v0.28.9/kube-flannel.yml) 里看（下载后 `grep image:`）：

```text
ghcr.io/flannel-io/flannel:v0.28.9              # flanneld 主镜像（container + initContainer 各引用一次）
ghcr.io/flannel-io/flannel-cni-plugin:v1.9.1-flannel3   # initContainer 装 CNI 二进制
```

flannel 镜像在 **ghcr.io**（不在 registry.k8s.io），离线收集时别漏。

### 2.4 完整清单 = 清单命令 + 自己补齐的三块

把上面拼起来，离线准备要覆盖 `images list` 之外的三块：

1. **node 节点也要的镜像**：`images list` 是站在 master 视角输出的。`kube-proxy` 和 `pause` 虽然在清单里，但它们在**每个 node 上都要运行**（kube-proxy 是 DaemonSet、pause 是所有 Pod 的沙箱母版）；
2. **网络插件镜像**：flannel 两个镜像在 ghcr.io，且同样每个节点都要；
3. **containerd 自己的沙箱镜像**：`/etc/containerd/config.toml` 的 `sandbox_image`（原笔记 2.5 节配置项），与 kubeadm 的 pause 统一成同一个 tag 最省事（见 6.1 节）。

### 2.5 网络插件换 calico 时：版本与镜像的确定方法（一键脚本）

**版本怎么确定**——flannel 和 calico 都是标准 GitHub release 流，用 API 拿最新版一条命令（`latest` 返回的是最新**正式版**，不含 RC/预发布）：

```bash
curl -s https://api.github.com/repos/flannel-io/flannel/releases/latest     | grep -m1 tag_name   # → v0.28.11
curl -s https://api.github.com/repos/projectcalico/calico/releases/latest   | grep -m1 tag_name   # → v3.33.1
```

要装指定老版本就把 URL 里的 `latest` 换成 `tags/<版本>`；版本号与 k8s 版本**没有绑定关系**，两者独立选。

**镜像怎么确定**——和 2.3 节 flannel 的方法一致：拿到版本号后**下载对应清单文件，实时提取 `image:` 字段**。不能凭记忆硬编码：实测 flannel v0.28.9 的 CNI 插件镜像 tag 是 `v1.9.1-flannel3`，而 v0.28.11 变成了 `v1.10.0-flannel1`——后缀命名不稳定，每个版本都要重新提取。

**一键脚本**（联网机执行，自动探测最新版本 + 提取镜像清单统一输出）：

```bash
#!/usr/bin/env bash
# detect-cni-images.sh —— 一键确定网络插件（flannel/calico）版本与镜像清单
# 用法：
#   bash detect-cni-images.sh                    # 自动探测两个 CNI 的最新版本
#   FLANNEL_VERSION=v0.28.9 CALICO_VERSION=v3.33.1 bash detect-cni-images.sh
set -euo pipefail

GH_API="https://api.github.com"

# ---------- 1. 版本确定：未指定时探测 GitHub 最新 release ----------
if [ -z "${FLANNEL_VERSION:-}" ]; then
  FLANNEL_VERSION=$(curl -fsSL "$GH_API/repos/flannel-io/flannel/releases/latest" \
    | grep -m1 '"tag_name"' | cut -d'"' -f4)
fi
if [ -z "${CALICO_VERSION:-}" ]; then
  CALICO_VERSION=$(curl -fsSL "$GH_API/repos/projectcalico/calico/releases/latest" \
    | grep -m1 '"tag_name"' | cut -d'"' -f4)
fi

TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT

extract_images() {
  # 从清单文件实时提取全部 image 字段（去重排序），不硬编码
  grep -oE '^[[:space:]]*image:[[:space:]]*[^[:space:]"]+' "$1" \
    | awk '{print $2}' | sort -u | sed 's/^/    /'
}

# ---------- 2. flannel ----------
FLANNEL_YML="$TMP/kube-flannel.yml"
curl -fsSL "https://github.com/flannel-io/flannel/releases/download/${FLANNEL_VERSION}/kube-flannel.yml" -o "$FLANNEL_YML"
echo "=================================================================="
echo " flannel ${FLANNEL_VERSION}（镜像托管在 ghcr.io）"
echo "=================================================================="
echo "  清单文件: kube-flannel.yml（官方 release 附件，kubectl apply 用它）"
echo "  Pod 网段 : $(grep -A2 'net-conf.json' "$FLANNEL_YML" | grep -oE '"Network": "[^"]+"' | cut -d'"' -f4)"
echo "  镜像清单 :"
extract_images "$FLANNEL_YML"

# ---------- 3. calico ----------
CALICO_YML="$TMP/calico.yaml"
CALICO_VXLAN_YML="$TMP/calico-vxlan.yaml"
curl -fsSL "https://raw.githubusercontent.com/projectcalico/calico/${CALICO_VERSION}/manifests/calico.yaml" -o "$CALICO_YML"
curl -fsSL "https://raw.githubusercontent.com/projectcalico/calico/${CALICO_VERSION}/manifests/calico-vxlan.yaml" -o "$CALICO_VXLAN_YML"
echo ""
echo "=================================================================="
echo " calico ${CALICO_VERSION}（镜像托管在 quay.io）"
echo "=================================================================="
echo "  清单文件: manifests/calico.yaml（BGP/IPIP 模式）"
echo "            manifests/calico-vxlan.yaml（VXLAN 模式，云环境/无 BGP 网络用）"
echo "  Pod 网段 : CALICO_IPV4POOL_CIDR —— 默认【注释状态】(192.168.0.0/16)，"
echo "             部署前必须取消注释并改成 kubeadm init 的 --pod-network-cidr 值"
echo "  镜像清单（BGP 模式清单提取）:"
extract_images "$CALICO_YML"
echo "  镜像清单（VXLAN 模式清单提取）:"
extract_images "$CALICO_VXLAN_YML"

# ---------- 4. 离线收集提示 ----------
echo ""
echo "=================================================================="
echo " 离线收集提示"
echo "=================================================================="
echo "  跨架构收集时 ctr pull/export 都要带 --platform linux/<arch>"
echo "  导入时必须 ctr -n k8s.io images import（kubelet 只查 k8s.io 命名空间）"
echo "  清单文件本身也要收集（离线 apply 用）:"
echo "    kube-flannel.yml / calico.yaml / calico-vxlan.yaml"
```

实测输出（2026-12-11）：

```text
 flannel v0.28.11（镜像托管在 ghcr.io）
  Pod 网段 : 10.244.0.0/16
  镜像清单 :
    ghcr.io/flannel-io/flannel-cni-plugin:v1.10.0-flannel1
    ghcr.io/flannel-io/flannel:v0.28.11

 calico v3.33.1（镜像托管在 quay.io）
  镜像清单（BGP 模式清单提取）:
    quay.io/calico/calico:v3.33.1
    quay.io/calico/node:v3.33.1
    quay.io/calico/third-party-cni-plugins:v3.33.1
  镜像清单（VXLAN 模式清单提取）: 同上 3 个
```

**flannel ↔ calico 关键差异**（离线收集时注意）：

| 差异点 | flannel | calico |
| ---- | ---- | ---- |
| 镜像仓库 | ghcr.io（2 个镜像） | **quay.io**（3 个镜像：`calico/node`、`calico/calico` 多功能镜像、`third-party-cni-plugins`） |
| 清单文件 | `kube-flannel.yml`（release 附件） | 仓库 `manifests/` 目录：`calico.yaml`（BGP/IPIP）或 `calico-vxlan.yaml`（VXLAN），二选一 |
| Pod 网段 | 清单内 `net-conf.json` 的 `Network`，与 pod_cidr 保持一致即可 | `CALICO_IPV4POOL_CIDR` 环境变量**默认注释**（默认 192.168.0.0/16），必须取消注释改成 pod_cidr，否则网段不匹配 |
| 多功能镜像注意 | 无 | `quay.io/calico/calico` 是多功能镜像（install-cni、kube-controllers、upgrade-ipam 共用同一个），**清单里有几处 image: 引用但实际只有 3 个镜像**，脚本已去重 |

**playbook 改造点**（换 calico 时）：02 号 play 的下载清单把 `kube-flannel.yml` 换成 `calico.yaml` 或 `calico-vxlan.yaml`；04 号 play 的「安装 flannel」任务改为 apply calico 清单，且「网段校验」任务要改——calico 的 CIDR 在注释状态，grep 校验逻辑不适用，改为校验清单中 `CALICO_IPV4POOL_CIDR` 的 value 已改成 pod_cidr（或 apply 后 `kubectl get ippools` 确认默认池网段）。镜像离线收集把 3 个 quay.io 镜像加进 images-node 即可（calico 也是每节点 DaemonSet）。

### 2.6 网络插件与 k8s 版本兼容对照表（官方文档核实，2026-12-11）

:::tip 两家官方的表述口径不同，先说清楚
- **calico**：官方维护逐版本「Supported versions」矩阵（docs.tigera.io 各版本 requirements 页），原文口径是 *"We test Calico vX against the following Kubernetes versions. Other versions may work, but we are not actively testing them."*——即官方只保证**实测过**的版本，表外版本"可能能用但官方不测"；
- **flannel**：官方**没有发布逐版本兼容矩阵**，README 只有一句清单层面的 *"For Kubernetes v1.17+"*，并明确 *"flanneld itself should work with any version of Kubernetes"*（清单特性与老版本不兼容，flanneld 本体无硬性版本要求）。因此下表 flannel 部分只有统一结论，无法给出逐版本范围——**原因：官方未提供该信息，无法确认**。
:::

**Calico ↔ Kubernetes 兼容矩阵**（全部取自 docs.tigera.io 对应版本 requirements 页的 Supported versions 部分）：

| 插件名称 | 插件版本 | 官方实测支持的 k8s 版本 | 不支持/限制说明 | 官方来源 |
| ---- | ---- | ---- | ---- | ---- |
| Calico | v3.33（当前最新） | 1.35 / 1.36 / 1.37 | 表外版本官方不主动测试；新版 k8s 建议升级 calico 配套 | [docs.tigera.io/calico/latest/.../requirements](https://docs.tigera.io/calico/latest/getting-started/kubernetes/requirements) |
| Calico | v3.32 | 1.34 / 1.35 / 1.36 | **k8s ≤ 1.20 不能用**（K8s API 变更）；1.21 可能可用但不再测试 | [docs.tigera.io/calico/3.32/.../requirements](https://docs.tigera.io/calico/3.32/getting-started/kubernetes/requirements) |
| Calico | v3.31 | 1.32 / 1.33 / 1.34 / 1.35 | **k8s ≤ 1.20 不能用**；1.21 可能可用但不再测试 | [docs.tigera.io/calico/3.31/.../requirements](https://docs.tigera.io/calico/3.31/getting-started/kubernetes/requirements) |
| Calico | v3.30 | 1.31 / 1.32 / 1.33 / 1.34 / 1.35 | **k8s ≤ 1.20 不能用**；1.21 可能可用但不再测试 | [docs.tigera.io/calico/3.30/.../requirements](https://docs.tigera.io/calico/3.30/getting-started/kubernetes/requirements) |
| Calico | v3.29 | 1.29 / 1.30 / 1.31 / 1.32 | **k8s ≤ 1.20 不能用**；1.21 可能可用但不再测试 | [docs.tigera.io/calico/3.29/.../requirements](https://docs.tigera.io/calico/3.29/getting-started/kubernetes/requirements) |
| Calico | v3.28 | 1.27 / 1.28 / 1.29 / 1.30 | **k8s ≤ 1.20 不能用**；1.21 可能可用但不再测试 | [docs.tigera.io/calico/3.28/.../requirements](https://docs.tigera.io/calico/3.28/getting-started/kubernetes/requirements) |
| Calico | v3.27 | 1.27 / 1.28 / 1.29 | **k8s ≤ 1.20 不能用**；1.21 可能可用但不再测试 | [docs.tigera.io/calico/3.27/.../requirements](https://docs.tigera.io/calico/3.27/getting-started/kubernetes/requirements) |
| flannel | 全版本（含 v0.28.x） | 清单要求 **k8s ≥ 1.17**（README 原文 *"For Kubernetes v1.17+"*）；flanneld 本体官方称任意 k8s 版本可用 | v1.6~1.15 需用 legacy 清单（不含 RBAC）；v1.16 需手动把 rbac `v1` 改 `v1beta1`；无逐版本兼容矩阵（官方未发布，无法确认） | [github.com/flannel-io/flannel](https://github.com/flannel-io/flannel#deploying-flannel-manually)、[Documentation/kubernetes.md](https://github.com/flannel-io/flannel/blob/master/Documentation/kubernetes.md) |

**从矩阵读出的实用规律**：

1. calico 每个版本实测 **3~5 个相邻 k8s 小版本**，且随新版发布滚动前移——选型规则：**calico 版本跟着 k8s 版本走**，装 k8s v1.37 至少要 calico v3.33，装 v1.34 可用 v3.31/v3.32/v3.30；
2. 反过来不成立：老 calico 装新 k8s 属于"官方不测试"区间（可能能用），生产环境不要这么赌；
3. flannel 对 k8s 版本几乎无门槛（≥1.17 即可），这也是它常被选作低版本/国产化环境默认插件的原因；
4. 另一官方口径限制：calico 的 kube-proxy `nftables` 模式要求 **k8s ≥ 1.31**（各版本 requirements 页 Supported kube-proxy modes 部分）。

## 3. v1.37.1 离线资源完整清单

### 3.1 容器镜像（9 个，注意节点分布）

| 镜像 | 版本 | master | node | 说明 |
| ---- | ---- | :----: | :----: | ---- |
| `registry.k8s.io/kube-apiserver` | v1.37.1 | ✓ | | 控制平面 |
| `registry.k8s.io/kube-controller-manager` | v1.37.1 | ✓ | | 控制平面 |
| `registry.k8s.io/kube-scheduler` | v1.37.1 | ✓ | | 控制平面 |
| `registry.k8s.io/etcd` | 3.7.0-0 | ✓ | | 控制平面存储（静态 Pod） |
| `registry.k8s.io/coredns/coredns` | v1.14.6 | ✓ | | 集群 DNS（Deployment 默认调度在控制平面） |
| `registry.k8s.io/kube-proxy` | v1.37.1 | ✓ | ✓ | 每节点 DaemonSet |
| `registry.k8s.io/pause` | 3.10.2 | ✓ | ✓ | 所有 Pod 的沙箱镜像 |
| `ghcr.io/flannel-io/flannel` | v0.28.9 | ✓ | ✓ | CNI 主镜像，每节点 DaemonSet |
| `ghcr.io/flannel-io/flannel-cni-plugin` | v1.9.1-flannel3 | ✓ | ✓ | flannel initContainer 用 |

**最容易漏的就是 node 侧 4 个**：漏了 `kube-proxy`/`pause`，node 加入后 Pod 全部卡 `ImagePullBackOff`（单 master 环境错误只在 node 上出现，master 上看不出异常）。

:::tip 三个镜像 tag 与 k8s 版本的对应关系
`etcd`/`coredns`/`pause` 的 tag **不是** k8s 版本号，而是 kubeadm 源码常量（2.2 节表格）。换 k8s 版本时这三个 tag 大概率要跟着换，用 2.1 节命令重新生成清单即可。
:::

### 3.2 二进制安装包（6 个，与原 playbook 下载清单一致）

| 文件 | 来源 | 作用 |
| ---- | ---- | ---- |
| `containerd-2.4.1-linux-<arch>.tar.gz` | GitHub containerd releases | 容器运行时 |
| `runc.<arch>` | GitHub runc releases | OCI 运行时 |
| `cni-plugins-linux-<arch>-v1.9.1.tgz` | GitHub containernetworking releases | CNI 插件二进制 |
| `containerd.service` | containerd 仓库 main 分支 | systemd 服务文件 |
| `kube-flannel.yml` | GitHub flannel releases | flannel 部署清单（04 号 play apply 它） |
| `nerdctl-full-2.4.1-linux-<arch>.tar.gz` | GitHub nerdctl releases | 可选，Docker 兼容 CLI |

### 3.3 rpm 包（最小 5 个 + 1 个 key；新版工具还会收集全部依赖）

| 文件 | 说明 |
| ---- | ---- |
| `kubelet-1.37.1-150500.1.1.<arch>.rpm` | 三件套之一（约 110MB） |
| `kubeadm-1.37.1-150500.1.1.<arch>.rpm` | 三件套之一 |
| `kubectl-1.37.1-150500.1.1.<arch>.rpm` | 三件套之一（约 100MB） |
| `kubernetes-cni-*.rpm` | kubeadm 的 rpm 依赖 |
| `cri-tools-*.rpm` | kubeadm 的 rpm 依赖（crictl） |
| `repomd.xml.key` | pkgs.k8s.io 仓库公钥——**离线环境必须提前下好**，否则本地安装过不了 gpg 校验 |

:::caution rpm 直链下载的备选方案
收集脚本用的是 `dnf download`（需要 RHEL 系环境）。如果收集机是 Ubuntu/Mac，两种办法：
1. 起一台联网的 Rocky/CentOS 虚拟机或容器专门跑第 5 节脚本的 rpm 部分；
2. 手动浏览仓库目录页 `https://pkgs.k8s.io/core:/stable:/v1.37/rpm/x86_64/`（arm64 架构把路径换成 `aarch64`），按 3.3 节文件名逐个下载——**cri-tools、kubernetes-cni 的具体版本号以仓库页面实际列出的为准，不要凭记忆猜**。

Debian/Ubuntu 系节点离线：思路相同，联网机上 `apt-get download kubelet kubeadm kubectl`（自动带依赖）下载 deb，离线机 `dpkg -i *.deb`；本文 playbook 的离线改造以 RedHat 分支为完整示例。
:::

### 3.4 离线资源总量参考

二进制包约 170MB（nerdctl-full 占 110MB）+ rpm 约 300MB + 镜像 tar 约 600MB（amd64，未再压缩），单架构全量 **1GB 出头**，U 盘即可搬运。

## 4. 多架构处理

### 4.1 架构映射关系

所有下载环节统一用这个映射，`uname -m` 的输出转成 Go 生态的架构名：

| 节点架构（`uname -m`） | 资源架构名 | 适用机器 |
| ------------------ | --------- | ------- |
| `x86_64` | `amd64` | 常见 x86 服务器/虚拟机 |
| `aarch64` | `arm64` | ARM 服务器、飞腾/鲲鹏、Apple Silicon 虚拟机 |

### 4.2 三类资源的架构差异点

| 资源 | 架构体现在哪 | 怎么处理 |
| ---- | ---------- | ------- |
| 二进制包 | **文件名里**：`linux-amd64` / `linux-arm64`，runc 是 `runc.amd64` / `runc.arm64` | 拼 URL 时替换架构段；rpm 加 `--arch=$(uname -m),noarch`（不限定会把 ppc64le/s390x 全拉下来） |
| rpm/deb | 仓库按架构分目录：`/rpm/x86_64/`、`/rpm/aarch64/` | pkgs.k8s.io 双架构都提供，按目标集群架构取 |
| 容器镜像 | 同一个镜像名背后是**多架构 manifest list**，拉取时按平台选具体架构 | `ctr images pull --platform linux/<arch>`（详见 4.3） |

### 4.3 镜像的跨架构下载（重点）

`ctr`/`docker` **默认拉取本机架构**的镜像层。所以：

- 联网机架构 = 集群架构：直接 `ctr images pull`，什么都不用加；
- 联网机架构 ≠ 集群架构（比如在 x86 笔记本上给 arm64 集群备资源）：必须显式指定平台，否则导出的 tar 全是 amd64 层，到 arm64 节点导入后起不来：

```bash
# ctr（containerd 自带，与目标机运行时同源，推荐）
ctr images pull --platform linux/arm64 registry.k8s.io/kube-apiserver:v1.37.1
ctr images export --platform linux/arm64 kube-apiserver-v1.37.1.tar registry.k8s.io/kube-apiserver:v1.37.1

# docker 等价写法（导出的 tar 同样能被目标机 ctr import）
docker pull --platform linux/arm64 registry.k8s.io/kube-apiserver:v1.37.1
docker save -o kube-apiserver-v1.37.1.tar registry.k8s.io/kube-apiserver:v1.37.1
```

推荐的 Go 工具在选择 ARM64 后会对镜像 manifest 和 Docker 拉取统一使用 `linux/arm64`，安装包与系统依赖也按该架构收集。旧版 5.2 脚本则通过 `TARGET_ARCH=arm64 bash collect-offline.sh` 指定架构。

:::caution 三个架构相关的经典坑
1. **导入必须带命名空间**：kubelet/crictl 只看 containerd 的 `k8s.io` 命名空间，`ctr images import` 不加 `-n k8s.io` 会导到 default 命名空间，看起来成功了但 Pod 就是拉不到镜像；
2. **rpm 下载必须限定架构**：`dnf download` 不加 `--arch` 默认下载全部架构，且 `--resolve` 解析异架构依赖直接报错（原笔记 3.6 节已说明）；
3. **export/import 平台参数要对齐**：`pull --platform linux/arm64` 拉的镜像，export 时同样带 `--platform linux/arm64`，多平台镜像混导会带进意外架构层。
:::

### 4.4 异构集群（amd64 与 arm64 混跑）

manifest list 机制下 k8s 本身支持异构集群，但离线模式要**两套架构的资源各收集一份**（脚本跑两次，一次 `TARGET_ARCH=amd64`、一次 `TARGET_ARCH=arm64`），且控制机 `fetch/copy` 分发链路不区分架构——原 playbook 用 `go_arch` 变量按**每台节点自己的 facts** 判断架构，二进制包和镜像 tar 需要在控制机按架构分目录管理后改 copy 的 src 路径。单架构集群（绝大多数场景）无需处理，按第 5 节正常收集即可。

## 5. 一键收集离线资源（联网机执行）

### 5.1 推荐：单 Go 入口收集安装包和镜像

进入本目录下的 `k8s-offline-install/`，确保本机 Docker 已启动，然后执行：

```bash
cd k8s-offline-install
go run k8s-offline-install.go
```

1. 选择 **1. 新获取资源**，输入架构、Kubernetes 版本、Flannel/Calico 和加速源（DaoCloud / gh-proxy / UCloud，前两者免费无需凭据；gh-proxy 为 `gh-proxy.org/docker/<原始镜像>` 前缀代理，与 DaoCloud 同构。UCloud 为最终备选：需要 AK/SK 和仓库配置且仅支持 AMD64，**选了 ARM64 后加速源菜单不显示 UCloud**）；生成清单后选择客户节点操作系统，再确认控制机沿用节点环境或单独选择控制机系统/架构，核对计划后自动下载安装包。
2. 再执行一次并选择 **2. 检测镜像**，检测通过后输入 `y`，自动使用 Docker 下载镜像并分包。
3. 安装包下载失败或第一次跳过下载时，可选择 **3. 下载离线安装包**，直接复用上次版本、架构和插件，并重新确认节点/控制机目标环境。

镜像或安装包下载前会检测同名解压目录、`.tar.gz` 和 `.sha256`；存在时列出并询问是否覆盖，输入 `y` 才重新下载替换，回车/`n` 保留原产物且不启动下载。

所有产物统一位于 `output/`，并细分为四类：`archives/` 按版本、系统和架构分目录保存待上传压缩包和 SHA256，`manifests/` 保存清单与状态，`images/` 保存镜像解压目录，`packages/` 保存安装包解压目录。其中 `output/manifests/accelerated-images.tsv` 供选项 2 检测和下载镜像，`output/manifests/k8s-offline-install.md` 是可读清单，`output/manifests/k8s-offline-install-state.yaml` 保存上次配置；源码根目录不再散落这些产物。

目标系统主菜单合并为 RHEL 系列、Ubuntu/Debian、银河麒麟高级服务器三类，再选择具体版本：RHEL 8/9/10、Ubuntu 22.04/24.04、Debian 12、麒麟 V10 SP1/SP2/SP3/SP3-2403。相同系列的包名清单一致，但系统包版本和依赖仍需按实际版本解析。程序使用对应系统的 Docker 容器；麒麟四个版本均有官方 `kylin-server-platform` 对应 tag。其他定制国产化节点通过 `OFFLINE_OS_IMAGE` 指定与客户一致的镜像，定制控制机使用 `OFFLINE_CONTROL_OS_IMAGE`；不能用 Rocky 的系统依赖代替麒麟依赖，也不能把节点架构的包安装到不同架构的控制机。

最终按版本、目标系统和架构生成独立归档目录，两个单独包及各自 SHA256 都放在其中：

```text
output/archives/k8s-offline-packages-<目标系统>-<K8s版本>-linux-<架构>/
├── k8s-offline-packages-<目标系统>-<K8s版本>-linux-<架构>.tar.gz
├── k8s-offline-packages-<目标系统>-<K8s版本>-linux-<架构>.tar.gz.sha256
├── k8s-accelerated-images-linux-<架构>.tar.gz
└── k8s-accelerated-images-linux-<架构>.tar.gz.sha256
```

两类单包都就绪且镜像包内实际版本与安装包一致时，还会在同一版本归档目录生成 `k8s-offline-bundle-<版本>-<目标系统>-<架构>.tar.gz` 及 SHA256，例如 `output/archives/k8s-offline-packages-rocky10-v1.38.0-linux-arm64/k8s-offline-bundle-1.38.0-rocky10-arm64.tar.gz`。整合包内平铺包含两个单包及各自 SHA256，可用于相同版本、系统和架构环境的直接复用；配套包缺失或版本不一致时不生成。

安装包中直接包含 containerd/runc/CNI/nerdctl、插件 YAML、节点 `rpms/` 或 `debs/`；节点系统包包含 kubeadm/kubelet/kubectl、kubernetes-cni、cri-tools、chrony、bash-completion、代理模式对应的用户态工具和解析出的依赖。控制机 Ansible 及 Python 依赖统一放在 `ansible-pip-pkgs/`，由部署脚本通过 `venv --without-pip` 和包内 pip wheel 离线引导安装；节点/控制机环境和代理模式见 `offline-packages.yaml`。解压方法见第 7 节，组件版本必须与 `group_vars/all.yml` 对齐。

组件版本无需用户选择，Go 工具按 K8s 版本自动校验兼容性（不匹配直接报错）：containerd 按 [官方支持矩阵](https://github.com/containerd/containerd/blob/main/RELEASES.md) 核对最低版本（K8s 1.32→2.0.1+、1.33→2.0.4+、1.34→2.0.6+、1.35→2.1.5+、1.36→2.2.0+、1.37+→2.3.0+/2.4.0+；1.25–1.31 按 CRI v1 硬边界 1.6.15+）；另有两条硬边界——containerd 2.x 不配 K8s ≤ 1.24（CRI v1alpha2 被移除）、containerd 1.x 不配 K8s ≥ 1.36（kubelet 移除 v1.y 支持）。校验结论写入 `offline-packages.yaml` 的 `component_compat_note` 并在终端展示。runc/CNI/nerdctl 跟随 containerd 生态、无独立 K8s 矩阵，仅做格式校验。

kube-proxy 模式（向导选择 + 自动推荐）：

Go 工具向导在选定版本后会先提示该版本的自动推荐模式（v1.33+ 为 nftables）及依据，回车采纳，也可改选 iptables（官方同样支持，例如 v1.38.0 最新版仍想用 iptables 的场景）。选择会同步决定 RPM/DEB 里的用户态工具包、`kube-proxy-config.yaml` 和 bundle 内 playbook 的 `kube_proxy_mode`。不选择时按下表自动推荐：

| Kubernetes | 自动推荐 / 收集包 | 原因 |
|---|---|---|
| v1.25~v1.28 | `iptables` / `iptables` | 无 nftables 后端，使用稳定模式 |
| v1.29~v1.30 | `iptables` / `iptables` | nftables 仍为 Alpha，不自动用于生产 |
| v1.31~v1.32 | `nftables` / `nftables` | Beta、特性门控默认开启，官方文章称其为更佳模式 |
| v1.33+ | `nftables` / `nftables` | v1.33 GA，功能完整且适用于生产环境 |

自动推荐为 iptables 的老版本（v1.30 及以前）不提供 nftables 选项；选择会记入 `k8s-offline-install-state.yaml`，沿用配置和主菜单 3 补下载时自动带上。非交互场景用 `KUBE_PROXY_MODE=iptables|nftables` 覆盖（优先级高于向导选择）。

配套 playbook 已改为生成包含 `InitConfiguration`、`ClusterConfiguration` 和 `KubeProxyConfiguration` 的 `kubeadm-init.yaml`，用 `kubeadm init --config` 真正应用该模式。离线包还包含 `kube-proxy-config.yaml` 供核对。bundle 内 playbook 的 `kube_proxy_mode` 已预填为收集时确定的字面量值，`k8s-offline-deploy.sh` 与 `offline-packages.yaml` 核对。

:::caution nftables 主机前提
所有节点必须满足 **Linux 内核 >= 5.13、nft >= 1.0.1**。playbook 会在 init 前检查。Rocky/RHEL 8、麒麟 V10 等常见旧内核系统如果无法满足，应显式把 Go 工具和 Ansible 同时改成 `iptables`，不要在不满足前提时强行使用 nftables。
:::

### 5.2 旧版手工 Shell 脚本（仅作原理参考）

以下脚本展示手工收集过程，**不再是推荐入口**：它固定为 Flannel，且只覆盖 Kubernetes RPM，不包含新版 Go 工具的多操作系统、chrony/bash-completion 和 DaoCloud 架构检查能力。

在**能访问公网的机器**上执行（需要 containerd 的 `ctr` 命令和 `curl`；rpm 部分需要 RHEL 系环境）。脚本与 `group_vars/all.yml` 的版本变量一一对应：

```bash
#!/usr/bin/env bash
# ============================================================
# collect-offline.sh —— 联网机一键收集 k8s v1.37.1 离线安装资源
# 用法：    bash collect-offline.sh
# 异构收集：TARGET_ARCH=arm64 bash collect-offline.sh
# 产物：    k8s-offline-v1.37.1-linux-<arch>/ 目录
# ============================================================
set -euo pipefail

# ---------- 版本变量（与 group_vars/all.yml 保持一致）----------
K8S_VERSION=v1.37.1
K8S_MINOR=1.37
CONTAINERD_VERSION=2.4.1
RUNC_VERSION=1.5.2
CNI_VERSION=v1.9.1
FLANNEL_VERSION=v0.28.9
NERDCTL_VERSION=2.4.1
REGISTRY=registry.k8s.io
# 以下三个 tag 来自 kubeadm v1.37.1 源码常量（笔记 2.2 节），
# 换 k8s 版本时用「kubeadm config images list」重新确认
COREDNS_VERSION=v1.14.6
ETCD_VERSION=3.7.0-0
PAUSE_VERSION=3.10.2

# ---------- 架构映射（x86_64→amd64 / aarch64→arm64）----------
case "${TARGET_ARCH:-$(uname -m)}" in
  x86_64)  GO_ARCH=amd64 ;;
  aarch64) GO_ARCH=arm64 ;;
  *) echo "不支持的架构：${TARGET_ARCH:-$(uname -m)}"; exit 1 ;;
esac
echo ">>> 目标架构：$(uname -m) → linux/${GO_ARCH}"

OUT_DIR=k8s-offline-${K8S_VERSION}-linux-${GO_ARCH}
mkdir -p ${OUT_DIR}/{pkgs,rpms,images-master,images-node}

# ---------- 1. 二进制安装包（GitHub，约 170MB）----------
echo ">>> 下载二进制安装包..."
( cd ${OUT_DIR}/pkgs
  curl -fLO https://github.com/containerd/containerd/releases/download/v${CONTAINERD_VERSION}/containerd-${CONTAINERD_VERSION}-linux-${GO_ARCH}.tar.gz
  curl -fLO https://github.com/opencontainers/runc/releases/download/v${RUNC_VERSION}/runc.${GO_ARCH}
  curl -fLO https://github.com/containernetworking/plugins/releases/download/${CNI_VERSION}/cni-plugins-linux-${GO_ARCH}-${CNI_VERSION}.tgz
  curl -fLO https://raw.githubusercontent.com/containerd/containerd/main/containerd.service
  curl -fLO https://github.com/flannel-io/flannel/releases/download/${FLANNEL_VERSION}/kube-flannel.yml
  curl -fLO https://github.com/containerd/nerdctl/releases/download/v${NERDCTL_VERSION}/nerdctl-full-${NERDCTL_VERSION}-linux-${GO_ARCH}.tar.gz
)

# ---------- 2. rpm：三件套 + 依赖 + gpg key（需 RHEL 系环境）----------
if command -v dnf >/dev/null 2>&1; then
  echo ">>> 配置 kubernetes 仓库并下载 rpm..."
  cat > /etc/yum.repos.d/kubernetes.repo <<REPO
[kubernetes]
name=Kubernetes
baseurl=https://pkgs.k8s.io/core:/stable:/v${K8S_MINOR}/rpm/
enabled=1
gpgcheck=1
gpgkey=https://pkgs.k8s.io/core:/stable:/v${K8S_MINOR}/rpm/repodata/repomd.xml.key
REPO
  PKG_VER=$(dnf --showduplicates list kubelet --disableexcludes=kubernetes \
    | awk '/^kubelet\./ {print $2}' | grep -F "${K8S_VERSION#v}-" | head -1)
  echo ">>> 解析到完整版本：kubelet-${PKG_VER}"
  dnf -y download --disableexcludes=kubernetes --resolve \
    --arch=$(uname -m),noarch --destdir ${OUT_DIR}/rpms \
    "kubelet-${PKG_VER}" "kubeadm-${PKG_VER}" "kubectl-${PKG_VER}" \
    kubernetes-cni cri-tools
  # 离线环境 gpg 校验要用本地 key（playbook 已适配，见笔记 6.3）
  curl -fL -o ${OUT_DIR}/rpms/repomd.xml.key \
    https://pkgs.k8s.io/core:/stable:/v${K8S_MINOR}/rpm/repodata/repomd.xml.key
else
  echo "!!! 本机没有 dnf，rpm 请在 RHEL 系环境下载（笔记 3.3 节备选方案）"
fi

# ---------- 3. 镜像：pull → export → rm（约 600MB）----------
echo ">>> 下载并导出镜像（linux/${GO_ARCH}）..."
PLATFORM=linux/${GO_ARCH}
download_image() {
  local img=$1 dir=$2
  local name="$(basename "${img%:*}")-${img##*:}.tar"
  ctr images pull --platform ${PLATFORM} "$img"
  ctr images export --platform ${PLATFORM} "${dir}/${name}" "$img"
  ctr images rm "$img"
  echo "    已导出 ${dir}/${name}"
}

# master 专用：控制平面 5 个（清单可用
# kubeadm config images list --kubernetes-version=${K8S_VERSION} 重新生成）
MASTER_IMAGES=(
  ${REGISTRY}/kube-apiserver:${K8S_VERSION}
  ${REGISTRY}/kube-controller-manager:${K8S_VERSION}
  ${REGISTRY}/kube-scheduler:${K8S_VERSION}
  ${REGISTRY}/coredns/coredns:${COREDNS_VERSION}
  ${REGISTRY}/etcd:${ETCD_VERSION}
)
# 所有节点都要：4 个（master 目录里放一份副本）
NODE_IMAGES=(
  ${REGISTRY}/kube-proxy:${K8S_VERSION}
  ${REGISTRY}/pause:${PAUSE_VERSION}
  ghcr.io/flannel-io/flannel:${FLANNEL_VERSION}
  ghcr.io/flannel-io/flannel-cni-plugin:v1.9.1-flannel3
)

for img in "${MASTER_IMAGES[@]}"; do download_image "$img" ${OUT_DIR}/images-master; done
for img in "${NODE_IMAGES[@]}"; do
  download_image "$img" ${OUT_DIR}/images-node
  cp ${OUT_DIR}/images-node/"$(basename "${img%:*}")-${img##*:}.tar" ${OUT_DIR}/images-master/
done

# ---------- 4. 清单校验 ----------
echo ">>> 收集完成：${OUT_DIR}/"
find ${OUT_DIR} -type f -exec ls -lh {} \; | awk '{print $5, $9}'
echo ">>> 下一步：把 pkgs/ 的内容平铺到控制机 k8s-pkgs/，"
echo "    rpms/ → k8s-pkgs/rpms/，images-master/ → k8s-pkgs/images-master/，"
echo "    images-node/ → k8s-pkgs/images-node/"
```

:::tip 换 k8s 版本时这个脚本怎么改
脚本头部的版本变量改两处即可，清单结构不用动：

1. `K8S_VERSION=v1.34.13`（以及 rpm 部分对应的 `K8S_MINOR=1.34`）；
2. 三个镜像 tag `COREDNS_VERSION` / `ETCD_VERSION` / `PAUSE_VERSION` 换成新 k8s 版本对应的常量值——确认方法：2.1 节的 kubeadm 单二进制跑一遍 `config images list`，或 2.2 节查该版本源码 constants.go。

flannel 版本与 k8s 版本无绑定关系，按需单独升级。
:::

:::tip 没有装 containerd 的收集机
镜像下载也可以用 docker（`docker pull --platform ...` + `docker save -o`，导出的 tar 目标机 `ctr import` 同样能导）。连 docker 都没有的最小环境：装个静态版 containerd（恰好就是本清单第一个包）即可获得 `ctr`。
:::

## 6. Ansible playbook 离线改造（镜像、安装包与系统包）

改造原则：**加一个 `offline_mode` 开关，联网任务跳过、本地导入任务接管**，其余任务（系统配置、解压安装、init/join、验证）全部复用原 playbook。

### 6.1 group_vars/all.yml 追加

```yaml
# ---------- 离线安装（离线笔记新增）----------
offline_mode: true           # true = 离线安装：跳过全部公网下载/镜像拉取，改用 k8s-pkgs/ 本地资源
                             # 联网环境装集群改回 false，行为与原 playbook 完全一致
pause_version: "3.10.2"      # 由 "3.10" 改为 kubeadm 实际版本：containerd 沙箱镜像与
                             # kubeadm 预拉清单的 pause 统一 tag，离线只需准备一个 pause 镜像

# kube-proxy 模式：bundle 部署时已预填为收集时确定的字面量值（向导选择或 v1.31+ 自动推荐 nftables），
# deploy.sh 会与 offline-packages.yaml 核对；此处 Jinja 写法仅作未预填时的兜底
kube_proxy_mode: "{{ 'nftables' if k8s_minor is version('1.31', '>=') else 'iptables' }}"
kubeadm_config_api_version: "{{ 'v1beta4' if k8s_minor is version('1.31', '>=') else 'v1beta3' }}"
```

改 `pause_version` 后，`pause_image` 变量（`registry.k8s.io/pause:3.10.2`）与 kubeadm `images list` 输出、第 5 节脚本收集的 pause 镜像**三者同 tag**，不会出现“沙箱镜像配的和导入的不是一个”的隐蔽问题。

### 6.2 改造点一：02 号 play 的 GitHub 下载 → 跳过

02 号 play 中三个任务各加一个 when（资源已在控制机）：

```yaml
    # 任务「统一在主节点下载所有安装包」加：
      when: not (offline_mode | bool)

    # 任务「从主节点拉取下载产物到控制机」加：
      when: not (offline_mode | bool)

    # 任务「将下载产物分发到所有节点」保持不变
    # （src 是控制机 k8s-pkgs/，离线/联网通用）
```

跳过下载后，分发任务直接从控制机 `k8s-pkgs/` 取收集好的 6 个文件（文件名与脚本产物天然一致），后续解压安装任务原样运行。

### 6.3 改造点二：03 号 play 的仓库配置与 rpm 下载 → 跳过，gpg key 改本地

RedHat 分支的 6 个任务加 when（其余 RedHat 任务不动）：

```yaml
    # 以下 6 个任务全部追加条件（在原 os_family 条件上 and）：
    #   1. 配置 pkgs.k8s.io yum 仓库
    #   2. 查询仓库中 kubelet 可用版本
    #   3. 校验目标版本在仓库中存在
    #   4. 主节点统一下载三件套及依赖 rpm
    #   5. 列出主节点已下载的全部 rpm
    #   6. 中转 rpm 到控制机
      when: ansible_facts['os_family'] == 'RedHat' and not (offline_mode | bool)
```

「分发 rpm 到所有节点」在离线模式单独用整目录 copy（原任务 loop 依赖联网模式的 find 结果）：

```yaml
    - name: 离线 | 整目录分发 rpm 到所有节点
      ansible.builtin.copy:
        src: "{{ playbook_dir }}/k8s-pkgs/rpms/"    # 结尾带 /：复制目录内容
        dest: "{{ download_dir }}/rpms/"
      when: ansible_facts['os_family'] == 'RedHat' and offline_mode | bool
```

「本地安装三件套及依赖」任务里把 gpg key 导入改为**本地 key 优先**（离线导本地文件，联网仍走 URL，无需开关判断）：

```yaml
      ansible.builtin.shell: |
        if rpm -q kubelet-{{ k8s_version | replace('v', '') }} >/dev/null 2>&1 \
           && rpm -q kubeadm-{{ k8s_version | replace('v', '') }} >/dev/null 2>&1 \
           && rpm -q kubectl-{{ k8s_version | replace('v', '') }} >/dev/null 2>&1; then
          echo "已安装，跳过"
          exit 0
        fi
        # 离线优先：本地有收集好的 key 用本地，否则回退 pkgs.k8s.io 在线 key
        KEY_SRC="{{ download_dir }}/rpms/repomd.xml.key"
        if [ -f "$KEY_SRC" ]; then
          rpm --import "$KEY_SRC"
        else
          rpm --import https://pkgs.k8s.io/core:/stable:/v{{ k8s_minor }}/rpm/repodata/repomd.xml.key
        fi
        dnf -y localinstall {{ download_dir }}/rpms/*.rpm --disableexcludes=kubernetes
```

Debian 分支离线：仓库配置、版本校验和在线 `apt install` 任务追加 `not (offline_mode | bool)`；本地安装统一使用 6.6 的**空软件源 + 本地 DEB**方式，APT 只能使用显式传入的本地文件。不要只用 `dpkg -i` 后再执行可能联网的 `apt-get -f install`，前者不能自行表达完整依赖修复，后者在离线机上会失败。Ubuntu 22.04 APT 2.4 的 `--no-download` 与本地 DEB 依赖求解组合实测会误报 `Unable to fetch some archives`，不再使用。

### 6.4 改造点三：04 号 play 的 crictl pull → ctr import

原 4.1 节两个任务（获取清单、逐个 pull）追加 `when: not (offline_mode | bool)`，并在其位置新增离线导入块：

```yaml
    # ---------- 4.1 离线 | 分发并导入 master 镜像（offline_mode）----------
    - name: 离线 | 分发镜像 tar 到主节点
      ansible.builtin.copy:
        src: "{{ playbook_dir }}/k8s-pkgs/images-master/"   # 9 个 tar：控制平面 5 + 全节点 4
        dest: "{{ download_dir }}/images/"
      when: offline_mode | bool and not k8s_initialized.stat.exists

    - name: 离线 | 列出镜像 tar 文件
      ansible.builtin.find:
        paths: "{{ download_dir }}/images"
        patterns: "*.tar"
      register: offline_image_tars
      when: offline_mode | bool and not k8s_initialized.stat.exists

    - name: 离线 | 导入镜像到 containerd k8s.io 命名空间
      # 关键：必须 -n k8s.io——kubelet/crictl 只查这个命名空间，
      # 不带 -n 会导到 default 命名空间，看着成功、Pod 拉不到
      ansible.builtin.command: ctr -n k8s.io images import "{{ item.path }}"
      loop: "{{ offline_image_tars.files }}"
      loop_control:
        label: "{{ item.path | basename }}"
      when: offline_mode | bool and not k8s_initialized.stat.exists
```

在「初始化控制平面」任务之后追加镜像就位校验（联网/离线两种模式都跑）：

```yaml
    - name: 校验关键镜像已在本地（crictl 查询，缺了 init 时才会暴露，提前失败）
      ansible.builtin.shell: crictl images | grep -F "{{ item }}"
      loop:
        - kube-apiserver
        - kube-controller-manager
        - kube-scheduler
        - kube-proxy
        - coredns
        - etcd
        - pause
        - flannel
      register: image_check
      changed_when: false
      failed_when: image_check.rc != 0
```

### 6.5 改造点四：05 号 play 的 node 加镜像导入

flannel/kube-proxy/pause 是每节点都要的镜像，node join 之前必须就位——否则 node 加入后 Pod 全卡 `ImagePullBackOff`。在 `hosts: k8s_nodes` play 中，把下面的导入任务放在 **`joined` 状态检查并注册结果之后、`kubeadm join` 之前**（不能在 `joined` 注册前引用 `joined.stat.exists`）：

```yaml
    # ---------- 离线 | node 节点导入所需镜像（offline_mode，join 前必须就位）----------
    - name: 离线 | 分发 node 镜像 tar（4 个：kube-proxy/pause/flannel/flannel-cni-plugin）
      ansible.builtin.copy:
        src: "{{ playbook_dir }}/k8s-pkgs/images-node/"
        dest: "{{ download_dir }}/images/"
      when: offline_mode | bool and not joined.stat.exists

    - name: 离线 | 列出 node 镜像 tar 文件
      ansible.builtin.find:
        paths: "{{ download_dir }}/images"
        patterns: "*.tar"
      register: offline_node_image_tars
      when: offline_mode | bool and not joined.stat.exists

    - name: 离线 | 导入 node 镜像到 k8s.io 命名空间（同 04 号 play，必须 -n k8s.io）
      ansible.builtin.command: ctr -n k8s.io images import "{{ item.path }}"
      loop: "{{ offline_node_image_tars.files }}"
      loop_control:
        label: "{{ item.path | basename }}"
      when: offline_mode | bool and not joined.stat.exists
```

flannel 的 Deployment 资源里没写 `imagePullPolicy`，tag 非 `latest` 时默认 `IfNotPresent`——本地已导入就直接用，不会再碰 ghcr.io。

### 6.6 系统包（chrony、bash-completion、iptables/nftables）的完全离线处理

新版 Go 工具已把 chrony、bash-completion、自动代理模式对应的系统包及其依赖一起放入 `rpms/` 或 `debs/`。因此不能再保留“离线节点配置本地 yum/apt 源”这一前置条件，应在 01 号 play 的「安装 chrony」任务之前加入本地分发和安装：

```yaml
    # ---------- 1.4 离线 | 提前分发并安装全部本地系统/K8s 包 ----------
    # 安装三件套发生在这里不会影响后续 02/03：containerd 仍按原顺序安装，
    # 03 的本地安装任务会幂等跳过已安装版本。
    - name: 离线 | 分发 RPM 到所有节点（RedHat/麒麟）
      ansible.builtin.copy:
        src: "{{ playbook_dir }}/k8s-pkgs/rpms/"
        dest: "{{ download_dir }}/rpms/"
      when: ansible_facts['os_family'] == 'RedHat' and offline_mode | bool

    - name: 离线 | RedHat/麒麟从本地 RPM 安装（禁止联网）
      ansible.builtin.shell: |
        set -o pipefail
        rpm --import "{{ download_dir }}/rpms/repomd.xml.key"
        dnf -y localinstall {{ download_dir }}/rpms/*.rpm --disableexcludes=kubernetes
      when: ansible_facts['os_family'] == 'RedHat' and offline_mode | bool

    - name: 离线 | 分发 DEB 到所有节点（Ubuntu/Debian）
      ansible.builtin.copy:
        src: "{{ playbook_dir }}/k8s-pkgs/debs/"
        dest: "{{ download_dir }}/debs/"
      when: ansible_facts['os_family'] == 'Debian' and offline_mode | bool

    - name: 离线 | Ubuntu/Debian 从本地 DEB 安装（禁用软件源）
      ansible.builtin.shell: |
        # $FILES 为经过安装状态、版本和基础系统包筛选后的本地 DEB 绝对路径，完整筛选见正式 01-prepare.yml。
        # 跳过条件要求版本一致，且 ${Status} 为 install ok installed 或 hold ok installed。
        # 03 会执行 apt-mark hold；rc 状态虽能查到 Version，但仍需重新安装。
        EMPTY_APT_DIR="$(mktemp -d)"
        trap 'rm -rf -- "$EMPTY_APT_DIR"' EXIT
        : > "$EMPTY_APT_DIR/sources.list"
        mkdir -p "$EMPTY_APT_DIR/sources.list.d"
        DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
          -o Dir::Etc::sourcelist="$EMPTY_APT_DIR/sources.list" \
          -o Dir::Etc::sourceparts="$EMPTY_APT_DIR/sources.list.d" \
          -o APT::Get::List-Cleanup=0 \
          $FILES
      when: ansible_facts['os_family'] == 'Debian' and offline_mode | bool
```

原「安装 chrony」任务增加以下条件，避免它再次访问在线仓库：

```yaml
    - name: 安装 chrony（联网模式）
      ansible.builtin.package:
        name: chrony
        state: present
      when: not (offline_mode | bool)
```

后面的 NTP 配置和 chrony 启动任务保持原逻辑。04 号 play 原「安装 bash-completion」任务同样追加 `when: not (offline_mode | bool)`，只跳过包管理器安装，后续 kubectl 补全配置仍正常执行。空 `sourcelist`/`sourceparts` 让 APT 无法使用任何远程仓库，本地闭包不完整时会直接报缺失依赖；`APT::Get::List-Cleanup=0` 保留节点原有 APT 索引缓存。该写法已用当前离线包的 86 个 DEB 在 Ubuntu 22.04 ARM64 容器实测：旧 `--no-download` 命令复现 `Unable to fetch some archives`，新命令安装成功且显示 `Need to get 0 B`。状态判断同时覆盖普通安装、版本锁定和卸载残留：`install ok installed` 与 `hold ok installed` 均为已安装，03 不得把 held 包误报缺失，01 在 hold 下重复执行为待安装 0；`deinstall ok config-files` 等 rc 状态仍需重新安装。99 号卸载 play 的安装包识别与残留检查同样兼容 hold。

### 6.7 控制机没有 ansible 命令时的离线安装

Ansible 只运行在控制机，受管 master/node 不需要安装。当前版本统一收集 `ansible-pip-pkgs/`（`ansible`、`pip`、`setuptools`、`wheel` 及 Python 依赖），不再使用 `ansible-rpms/`、`ansible-debs/` 或 `ansible-package.txt`。控制机只需有 Python 3，无需 `ensurepip`/`python3-venv` 的 pip 组件，也无需联网：

```bash
cd k8s-ansible
python3 -m venv --without-pip k8s-ansible-venv
PIP_WHL="$(find k8s-pkgs/ansible-pip-pkgs -maxdepth 1 -name 'pip-*-py3-none-any.whl' | head -1)"
k8s-ansible-venv/bin/python "$PIP_WHL/pip" \
  install --no-index --find-links=k8s-pkgs/ansible-pip-pkgs pip
k8s-ansible-venv/bin/pip install --no-index \
  --find-links=k8s-pkgs/ansible-pip-pkgs ansible
k8s-ansible-venv/bin/ansible --version
k8s-ansible-venv/bin/ansible-playbook --version
```

`k8s-offline-deploy.sh` 会自动完成上述过程并复用已有虚拟环境。wheel 必须按控制机操作系统和架构收集，不能拿节点 DEB/RPM 或其他平台的 wheel 凑依赖。

:::warning 不要把控制机 Ansible 依赖分发到所有节点
节点只使用 `rpms/` 或 `debs/`；`ansible-pip-pkgs/` 只留在控制机。RPM 的 `--disablerepo='*'` 与 DEB 的空软件源配置都是为了防止安装过程访问公网。
:::

## 7. 离线部署执行步骤（测试清单）

服务器端推荐使用 `k8s-offline-install/k8s-offline-deploy.sh`。把该脚本、一个 `k8s-offline-bundle-*.tar.gz` 和对应 SHA256 上传到任意目录即可，也可使用已解出的两个单包；先执行 `bash k8s-offline-deploy.sh` 完成整合包及内部单包校验、资源解压、Ansible 离线安装及 `inventory.ini` 模板生成。Ubuntu/Debian 的 `sh` 通常是 `dash`，不支持 `pipefail`；脚本入口已兼容，误用 `sh k8s-offline-deploy.sh` 时会自动切换到 Bash 并保留全部参数。手工替换清单中的示例 IP/主机名并删除 `CHANGE_ME`，核对 `group_vars/all.yml` 后，再执行 `bash k8s-offline-deploy.sh --deploy`。生产环境无需开放 root 远程登录：在 `[k8s_cluster:vars]` 设置 `ansible_user=实际普通用户`、`ansible_become_method=sudo`、`ansible_become_user=root`（是否提权由各 play 的 `become: true` 控制，不在 inventory 全局打开），控制机用密钥 SSH 到节点；NOPASSWD sudo 直接部署，密码 sudo 使用 `bash k8s-offline-deploy.sh --deploy --ask-become-pass`（卸载同理加 `-K`）。脚本会先检查所有节点的 SSH 和 root/sudo 提权，再执行 playbook。控制机本身也可用普通用户运行脚本，只在本机校时需要 sudo。脚本自动检查脚本目录、当前目录、其中的 `archives/` 及下一级 `k8s-offline-packages-*-linux-*` 版本归档目录，不固定 `/data/k8s`，版本或架构不一致会停止。检测到已有 `k8s-pkgs/` 或 `inventory.ini` 时会询问是否覆盖：`y` 替换并保留 `.backup.*` 备份，回车/`n` 保留原文件。仍需准备配套 `site.yml`、`plays/` 和 `group_vars/all.yml`，它们不包含在资源压缩包中。

以下为不使用脚本时的手动命令：

```bash
# ===== 联网收集机 =====
cd k8s-offline-install
go run k8s-offline-install.go   # 选 1：生成清单并下载安装包
go run k8s-offline-install.go   # 选 2：检测并下载镜像
cd output/archives/k8s-offline-packages-<目标系统>-<K8s版本>-linux-<架构>
sha256sum -c k8s-offline-packages-*.sha256
sha256sum -c k8s-accelerated-images-linux-*.sha256
cd ../../..

# ===== 将对应版本归档目录中的两个压缩包拷贝到控制机（scp / U 盘）后解压 =====
mkdir -p k8s-ansible/k8s-pkgs
tar -xzf k8s-offline-packages-*.tar.gz -C k8s-ansible/k8s-pkgs/
tar -xzf k8s-accelerated-images-linux-*.tar.gz -C k8s-ansible/k8s-pkgs/
# 核对：二进制和插件 YAML 平铺，节点 rpms/debs、控制机 ansible-pip-pkgs、
#       images-master/、images-node/ 均存在

# ===== 控制机 =====
# 0. 没有 ansible 命令时，按 6.7 用 ansible-pip-pkgs/ 离线创建虚拟环境
# 1. group_vars/all.yml：offline_mode: true；K8s/pause/containerd/runc/CNI/nerdctl 版本与产物一致
#    kube_proxy_mode 按 k8s_minor 自动判断；手动覆盖时须与 offline-packages.yaml 一致
# 2. 按 6.2~6.6 改造 playbook，包含本地 RPM/DEB 与系统包安装；Calico 按 2.5 节替换清单任务
# 3. inventory.ini 改节点 IP；生产环境配置普通用户 ansible_user + become/sudo，无需 root 远程登录
ansible --version
ansible all -i inventory.ini -m ping -e ansible_become=false  # SSH 连通性
ansible all -i inventory.ini -b -m shell -a 'test "$(id -u)" -eq 0'  # root/sudo 提权检查
ansible-playbook -i inventory.ini site.yml --syntax-check
ansible-playbook -i inventory.ini site.yml      # 全程内网，失败即中止，可重跑
# 密码 sudo：提权检查和正式 playbook 加 --ask-become-pass（-K）

# ===== 部署后抽查（任意节点）=====
crictl images | grep -c registry.k8s.io         # master 应 ≥7
crictl images | grep -E 'flannel|calico'         # 每台节点都应有本次选择的 CNI
kubectl get nodes -o wide                       # 全部 Ready
kubectl get pods -A                             # 全部 Running
kubectl -n kube-system get cm kube-proxy -o yaml | grep 'mode:'  # 与自动策略一致
```

:::tip 联网/离线双模式
`offline_mode: false`（默认联网）时 playbook 行为与原笔记完全一致——离线改造的 when 条件全部让路，原有下载/拉取逻辑原样生效。一套 playbook 同时维护两种部署方式。
:::
