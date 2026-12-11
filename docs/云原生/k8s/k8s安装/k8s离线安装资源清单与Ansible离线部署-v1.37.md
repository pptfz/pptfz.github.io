[toc]

# k8s 离线安装资源清单与 Ansible 离线部署（v1.37）

> 本文是[《使用Ansible一键部署k8s集群（v1.37）》](./使用Ansible一键部署k8s集群-v1.37.md)的**配套离线方案**：在完全无法访问公网的内网环境里，仍然用同一套 ansible playbook 完成部署。做法是——在一台能联网的机器上把**全部安装包和容器镜像提前收集好**，拷到控制机后切换 `offline_mode` 开关重跑 playbook。
>
> 核心回答三个问题：
>
> 1. **装某个 k8s 版本，怎么确定需要哪些镜像**（第 2 节，通用方法）
> 2. **怎么提前下载**，包括不同机器架构（第 4、5 节）
> 3. **ansible playbook 要改哪几处**才能离线跑（第 6 节，共 4 个联网点）

## 1. 离线安装的整体思路

k8s 安装过程中会联网的东西只有两类：

| 类别 | 内容 | 原来在哪联网 | 离线做法 |
| ---- | ---- | ---------- | ------- |
| 安装包 | containerd/runc/CNI/nerdctl 二进制、kubelet 三件套 rpm、flannel 的 kube-flannel.yml | GitHub、pkgs.k8s.io | 联网机下载好，放控制机 `.k8s-pkgs/`，playbook 改为纯内网 copy 分发 |
| 容器镜像 | 控制平面 7 个 + flannel 2 个（见 3.1 节） | registry.k8s.io、ghcr.io | 联网机 `ctr pull` 后 `ctr export` 成 tar，playbook 改为 `ctr -n k8s.io images import` 导入 |

流程：

```
联网收集机（任意能上网的机器）
   │  bash collect-offline.sh（第 5 节脚本）
   ▼
k8s-offline-v1.37.1-linux-amd64/     ← 按架构命名的资源目录
   ├── pkgs/            二进制安装包 6 个
   ├── rpms/            三件套 rpm 5 个 + gpg key
   ├── images-master/   master 需要的镜像 tar 9 个
   └── images-node/     node 需要的镜像 tar 4 个
   │  scp / U 盘拷贝到控制机
   ▼
控制机 k8s-ansible/.k8s-pkgs/        ← playbook 同目录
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

### 3.3 rpm 包（5 个 + 1 个 key，RedHat 系）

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

第 5 节脚本已把 `--platform` 封装好，异构收集只需 `TARGET_ARCH=arm64 bash collect-offline.sh`。

:::caution 三个架构相关的经典坑
1. **导入必须带命名空间**：kubelet/crictl 只看 containerd 的 `k8s.io` 命名空间，`ctr images import` 不加 `-n k8s.io` 会导到 default 命名空间，看起来成功了但 Pod 就是拉不到镜像；
2. **rpm 下载必须限定架构**：`dnf download` 不加 `--arch` 默认下载全部架构，且 `--resolve` 解析异架构依赖直接报错（原笔记 3.6 节已说明）；
3. **export/import 平台参数要对齐**：`pull --platform linux/arm64` 拉的镜像，export 时同样带 `--platform linux/arm64`，多平台镜像混导会带进意外架构层。
:::

### 4.4 异构集群（amd64 与 arm64 混跑）

manifest list 机制下 k8s 本身支持异构集群，但离线模式要**两套架构的资源各收集一份**（脚本跑两次，一次 `TARGET_ARCH=amd64`、一次 `TARGET_ARCH=arm64`），且控制机 `fetch/copy` 分发链路不区分架构——原 playbook 用 `go_arch` 变量按**每台节点自己的 facts** 判断架构，二进制包和镜像 tar 需要在控制机按架构分目录管理后改 copy 的 src 路径。单架构集群（绝大多数场景）无需处理，按第 5 节正常收集即可。

## 5. 一键收集脚本（联网机执行）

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
echo ">>> 下一步：把 pkgs/ 的内容平铺到控制机 .k8s-pkgs/，"
echo "    rpms/ → .k8s-pkgs/rpms/，images-master/ → .k8s-pkgs/images-master/，"
echo "    images-node/ → .k8s-pkgs/images-node/"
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

## 6. Ansible playbook 离线改造（4 个联网点）

改造原则：**加一个 `offline_mode` 开关，联网任务跳过、本地导入任务接管**，其余任务（系统配置、解压安装、init/join、验证）全部复用原 playbook。

### 6.1 group_vars/all.yml 追加

```yaml
# ---------- 离线安装（离线笔记新增）----------
offline_mode: true           # true = 离线安装：跳过全部公网下载/镜像拉取，改用 .k8s-pkgs/ 本地资源
                             # 联网环境装集群改回 false，行为与原 playbook 完全一致
pause_version: "3.10.2"      # 由 "3.10" 改为 kubeadm 实际版本：containerd 沙箱镜像与
                             # kubeadm 预拉清单的 pause 统一 tag，离线只需准备一个 pause 镜像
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
    # （src 是控制机 .k8s-pkgs/，离线/联网通用）
```

跳过下载后，分发任务直接从控制机 `.k8s-pkgs/` 取收集好的 6 个文件（文件名与脚本产物天然一致），后续解压安装任务原样运行。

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
        src: "{{ playbook_dir }}/.k8s-pkgs/rpms/"    # 结尾带 /：复制目录内容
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

Debian 分支离线：仓库配置/版本校验/apt install 同理跳过，改用 `dpkg -i` 装 `.k8s-pkgs/debs/` 下的本地 deb（收集方法见 3.3 节）。

### 6.4 改造点三：04 号 play 的 crictl pull → ctr import

原 4.1 节两个任务（获取清单、逐个 pull）追加 `when: not (offline_mode | bool)`，并在其位置新增离线导入块：

```yaml
    # ---------- 4.1 离线 | 分发并导入 master 镜像（offline_mode）----------
    - name: 离线 | 分发镜像 tar 到主节点
      ansible.builtin.copy:
        src: "{{ playbook_dir }}/.k8s-pkgs/images-master/"   # 9 个 tar：控制平面 5 + 全节点 4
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

flannel/kube-proxy/pause 是每节点都要的镜像，node join 之前必须就位——否则 node 加入后 Pod 全卡 `ImagePullBackOff`。在 `hosts: k8s_nodes` play 的最前面（`joined` 检查之前）插入：

```yaml
    # ---------- 离线 | node 节点导入所需镜像（offline_mode，join 前必须就位）----------
    - name: 离线 | 分发 node 镜像 tar（4 个：kube-proxy/pause/flannel/flannel-cni-plugin）
      ansible.builtin.copy:
        src: "{{ playbook_dir }}/.k8s-pkgs/images-node/"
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

### 6.6 系统包（chrony、bash-completion）的离线处理

01 号 play 装 chrony、04 号 play 装 bash-completion 走的是**系统软件源**，不走公网 k8s 资源。离线环境给节点配好本地 yum 源（挂载系统 ISO 做 `file://` 源，或内网镜像源）即可，playbook 无需改动；若最小化系统已预装 chrony，任务幂等自动跳过。

## 7. 离线部署执行步骤（测试清单）

```bash
# ===== 联网收集机 =====
bash collect-offline.sh                      # 产出 k8s-offline-v1.37.1-linux-amd64/
# 核对产物：pkgs 6 个文件、rpms 6 个、images-master 9 个 tar、images-node 4 个 tar

# ===== 拷贝到控制机（scp / U 盘）=====
cp k8s-offline-*-linux-amd64/pkgs/*   k8s-ansible/.k8s-pkgs/        # 平铺
cp -r k8s-offline-*-linux-amd64/rpms  k8s-ansible/.k8s-pkgs/
cp -r k8s-offline-*-linux-amd64/images-master k8s-ansible/.k8s-pkgs/
cp -r k8s-offline-*-linux-amd64/images-node   k8s-ansible/.k8s-pkgs/

# ===== 控制机 =====
# 1. group_vars/all.yml：offline_mode: true，pause_version: "3.10.2"
# 2. 按 6.2~6.5 改造 playbook（共 4 个联网点）
# 3. inventory.ini 改节点 IP，SSH 免密照旧
ansible all -i inventory.ini -m ping            # 连通性
ansible-playbook -i inventory.ini site.yml --syntax-check
ansible-playbook -i inventory.ini site.yml      # 全程内网，失败即中止，可重跑

# ===== 部署后抽查（任意节点）=====
crictl images | grep -c registry.k8s.io         # master 应 ≥7
crictl images | grep flannel                    # 每台节点都应有
kubectl get nodes -o wide                       # 全部 Ready
kubectl get pods -A                             # 全部 Running
```

:::tip 联网/离线双模式
`offline_mode: false`（默认联网）时 playbook 行为与原笔记完全一致——离线改造的 when 条件全部让路，原有下载/拉取逻辑原样生效。一套 playbook 同时维护两种部署方式。
:::
