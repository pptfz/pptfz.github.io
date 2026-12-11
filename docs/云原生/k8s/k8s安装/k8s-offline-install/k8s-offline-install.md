# k8s v1.37.4 离线安装镜像清单

- **架构**：linux/amd64
- **网络插件**：calico v3.33.1
- **生成时间**：2026-12-11 16:30
- **兼容性**：calico 3.33.x 官方实测支持 k8s 1.35、1.36、1.37，当前 v1.37.4 在列

## 下载内容总览

镜像 10 个：仅 master 5 个 ｜ 仅 node 0 个 ｜ master 和 node 都需要 5 个

文件 1 个：网络插件部署清单（在 master 上 kubectl apply 部署）

## 镜像明细

### 控制平面镜像（仅 master）

| 组件 | 镜像（含版本 tag） | 用途 |
|---|---|---|
| kube-apiserver | `registry.k8s.io/kube-apiserver:v1.37.4` | API 服务器，控制平面核心入口 |
| kube-controller-manager | `registry.k8s.io/kube-controller-manager:v1.37.4` | 控制器管理器，维护集群期望状态 |
| kube-scheduler | `registry.k8s.io/kube-scheduler:v1.37.4` | 调度器，为 Pod 分配节点 |
| etcd | `registry.k8s.io/etcd:3.7.0-0` | 集群数据存储（控制平面静态 Pod） |
| coredns | `registry.k8s.io/coredns/coredns:v1.14.6` | 集群 DNS（路径为双段 coredns/coredns） |

### 全节点镜像（master + 所有 node）

| 组件 | 镜像（含版本 tag） | 用途 |
|---|---|---|
| kube-proxy | `registry.k8s.io/kube-proxy:v1.37.4` | 每节点 Service 转发（DaemonSet） |
| pause | `registry.k8s.io/pause:3.10.2` | Pod 沙箱母版镜像（containerd 沙箱配置需用同 tag） |

### 网络插件镜像（calico v3.33.1，master 和 node 都要）

| 组件 | 镜像（含版本 tag） | 用途 |
|---|---|---|
| calico | `quay.io/calico/calico:v3.33.1` | 多功能镜像（install-cni / kube-controllers / upgrade-ipam 共用） |
| calico | `quay.io/calico/third-party-cni-plugins:v3.33.1` | 上游 CNI 插件（portmap/host-local 等） |
| calico | `quay.io/calico/node:v3.33.1` | 每节点代理（DaemonSet），BGP/VXLAN 数据面 |

## 需要下载的文件

| 文件 | 地址 | 用途 | 适用节点 |
|---|---|---|---|
| calico.yaml | https://raw.githubusercontent.com/projectcalico/calico/v3.33.1/manifests/calico.yaml | calico 网络插件部署清单（kubectl apply 部署插件用） | master |

## 一键复制汇总区

### [1] master 节点需要下载的镜像

```
registry.k8s.io/kube-apiserver:v1.37.4
registry.k8s.io/kube-controller-manager:v1.37.4
registry.k8s.io/kube-scheduler:v1.37.4
registry.k8s.io/etcd:3.7.0-0
registry.k8s.io/coredns/coredns:v1.14.6
```

### [2] node 节点需要下载的镜像

（无：当前清单中没有仅 node 节点需要的镜像）

### [3] master 和 node 都需要下载的镜像

```
registry.k8s.io/kube-proxy:v1.37.4
registry.k8s.io/pause:3.10.2
quay.io/calico/calico:v3.33.1
quay.io/calico/third-party-cni-plugins:v3.33.1
quay.io/calico/node:v3.33.1
```

### [4] 需要下载的文件

master 节点：下载后在 master 上 kubectl apply 部署

```
https://raw.githubusercontent.com/projectcalico/calico/v3.33.1/manifests/calico.yaml
```

## 使用提示

1. 本清单镜像均为多架构 manifest list，下载时按目标架构指定平台：

   ```
   ctr images pull --platform linux/amd64 <镜像>
   ```

2. 离线导入：必须 `ctr -n k8s.io images import`（kubelet 只查 k8s.io 命名空间）
3. pod 网段：flannel 改 kube-flannel.yml 的 Network；calico 取消 CALICO_IPV4POOL_CIDR 注释改成 pod_cidr
4. 本工具只生成清单，不执行下载/安装
