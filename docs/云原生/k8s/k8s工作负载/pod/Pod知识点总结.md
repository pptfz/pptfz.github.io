# Pod 知识点总结

本篇是 pod 目录全部 20 篇笔记的知识点串讲与提炼，按“本质 → 创建 → 生命周期 → 容器协作 → 运行保障 → 数据与身份 → 安全隔离 → 调度运维”的主线组织。各主题的完整细节请查阅对应笔记（Pod创建流程详解、pod生命周期、pod健康检查、Pod资源请求、限制与QoS 等）。

官方文档：

- [Pod 概念](https://kubernetes.io/zh-cn/docs/concepts/workloads/pods/)
- [Pod 生命周期](https://kubernetes.io/zh-cn/docs/concepts/workloads/pods/pod-lifecycle/)
- [Init 容器](https://kubernetes.io/zh-cn/docs/concepts/workloads/pods/init-containers/)
- [边车容器](https://kubernetes.io/zh-cn/docs/concepts/workloads/pods/sidecar-containers/)
- [干扰与 PDB](https://kubernetes.io/zh-cn/docs/concepts/workloads/pods/disruptions/)
- [调试运行中的 Pod（临时容器）](https://kubernetes.io/zh-cn/docs/tasks/debug/debug-application/debug-running-pod/)

## 一、Pod 的本质

**Pod 是 Kubernetes 中最小可部署、可调度的计算单元**，不是"容器"本身。一个 Pod 封装一个或多个紧密协作的容器，以及它们的共享运行上下文：

- **网络**：同一 Pod 内所有容器共享同一个网络命名空间——相同的 IP、端口空间、主机名，容器之间直接用 `localhost` 通信。不同 Pod 的 IP 互不相同，跨 Pod 只能走 IP 网络。
- **IPC**：同一 Pod 内可用 SystemV 信号量、POSIX 共享内存等进程间通信方式。
- **存储**：Pod 级声明 volumes，容器各自挂载，实现文件共享；但每个容器的根文件系统依然是隔离的。
- **地基**：每个 Pod 至少有一个 `pause`（infra）容器，它是 Pod 里第一个启动的容器，负责创建并持有整个 Pod 的共享命名空间，后续业务容器只是"加入"它已有的命名空间。pause 挂了整个 Pod 网络就塌了。

:::tip 为什么要有 Pod 这一层
Kubernetes 想管理的不是单个进程，而是"紧密协作的一组进程"（如主应用 + 日志收集的边车组合）。Pod 把这种亲和性组合抽象成"逻辑主机"，作为一个整体调度、共生死。这也是"一个容器一个进程"的最佳实践能成立的前提——需要多进程协作时，用 Pod 而不是往一个容器里塞多进程。
:::

Pod 的典型用法有两种：单容器 Pod（最常见，Pod 是容器的包装器）和多容器 Pod（边车模式等高级场景）。注意**扩副本不等于多容器**：要横向扩展应该多建 Pod，而不是在一个 Pod 里塞多个同类容器。

Pod 是"用后即抛"的一次性实体，通常不直接创建，而是由 Deployment、StatefulSet、DaemonSet 等工作负载资源通过 Pod 模板管理，获得副本管理与自愈能力。

## 二、Pod 创建流程

这条链是面试和排障的主干，对应三篇递进笔记：Pod创建流程详解（宏观）、图解kubernetes pod创建流程大揭秘（图示）、pod创建流程代码版本kubelet篇（源码级）。

```text
kubectl apply (YAML)
    │
    ▼
API Server：认证 → 鉴权 → 准入控制 → 写入 etcd（此时 Pod 状态 Pending，未绑定节点）
    │
    ▼
Scheduler：监听未绑定节点的 Pod
    ├─ 预选（Filter）：过滤资源不足、端口冲突、不满足亲和性/污点的节点
    ├─ 优选（Score）：给候选节点打分（资源均衡、镜像本地性等）
    └─ 绑定：通过 API Server 将 nodeName 写回 etcd
    │
    ▼
kubelet（目标节点）：监听到分配给自己的 Pod
    ├─ 准入检查：重启上限、资源是否满足等
    ├─ CRI：调用容器运行时（containerd）创建容器，先拉起 pause 容器
    ├─ CNI：网络插件为 Pod 分配 IP（sandbox 初始化阶段）
    ├─ CSI：挂载存储卷
    └─ 状态回写：通过 API Server 更新 Pod 状态到 etcd
```

四个关键角色各管一段：

- **API Server**：唯一入口，所有组件之间不直接通信，都通过它读写 etcd
- **etcd**：唯一持久化存储
- **Scheduler**：决定 Pod 去哪个节点，只管"选地"，不管落地
- **kubelet**：本节点的执行者，维护期望状态与实际状态的调和（reconcile）循环

排障思路：Pod 卡在 `Pending` 先看是没调度（`kubectl describe` 看 Events 里有无 Scheduler 记录）还是调度后起不来（拉镜像失败、Init 容器卡住、探针不过等）。

## 三、Pod 生命周期与状态

### 3.1 Pod 阶段（status.phase）

| 阶段 | 含义 |
| --- | --- |
| `Pending` | 已创建但未运行：等待调度、拉镜像、跑 Init 容器 |
| `Running` | 已绑定节点，至少一个容器在运行 |
| `Succeeded` | 所有容器成功退出且不会重启（Job 场景的终态） |
| `Failed` | 所有容器已终止且至少一个失败退出 |
| `Unknown` | kubelet 失联（常见于节点宕机、网络隔离） |

高频排障状态（不是 phase，是原因）：`CrashLoopBackOff`——容器反复崩溃重启，kubelet 指数退避（10s 起翻倍，上限 5 分钟）；`ImagePullBackOff`——拉镜像失败；`Init:`/`Init:CrashLoopBackOff`——Init 容器阶段卡住。

### 3.2 Pod 状况（conditions）

`PodScheduled`（已调度）、`Initialized`（Init 全部完成）、`ContainersReady`、`Ready`（可接流量）。Service 端点收集只看 `Ready`。

### 3.3 重启策略（restartPolicy）

`Always`（默认，容器无论因何退出都重启）/ `OnFailure` / `Never`。注意它是**容器级行为、Pod 级配置**，只管容器退出，不管 Pod 被节点故障摧毁——Pod 本身不会被"重启"，重建靠控制器。

### 3.4 终止流程

删除 Pod → 对象标记 `deletionTimestamp` → 端点摘除 → kubelet 触发 `PreStop` 钩子 → 发送 `SIGTERM` → 等待 `terminationGracePeriodSeconds`（默认 30s）→ 超时 `SIGKILL`。优雅退出靠 PreStop + 应用正确处理 SIGTERM。

## 四、容器协作：Init 容器、Hook、边车

### 4.1 Init 容器

在业务容器之前**按序串行**执行的"先遣队"，每个必须成功退出（exit 0）才轮到下一个，全部完成后业务容器才并行启动。典型用途：等待依赖服务就绪、注册自身、下配置、克隆代码。

关键约束：

- 常规 Init 容器**不支持** `lifecycle`、`livenessProbe`、`readinessProbe`、`startupProbe`（它必须跑完就退出，没有"就绪"概念）
- 失败时按 `restartPolicy` 重试；Init 全部成功前 Pod 不会 Ready
- Init 容器改变不会触发 Pod 重启（仅限改 image）
- 资源计算：Pod 有效 request/limit 取"所有应用容器之和"与"所有 Init 容器最大值"二者的较大者——Init 阶段能独占预留资源

### 4.2 Pod Hook（生命周期钩子）

- `PostStart`：容器创建后立即触发，**与入口进程异步并发**，不保证先于业务进程执行完
- `PreStop`：容器终止前同步触发，是优雅退出关键（摘流量、刷缓存）。注意：PreStop 执行时间计入优雅终止宽限期

两种实现：`exec`（执行命令）、`httpGet`（调 HTTP 端点）。

### 4.3 原生边车容器（GA v1.33）

普通多容器 Pod 的问题是边车与业务容器启动/终止顺序不受控（日志容器可能被提前杀、业务起来时代理还没就绪）。原生边车的解法：**把边车放在 `initContainers` 列表里并设置 `restartPolicy: Always`**，即"Init 容器的边车特例"：

- 启动顺序受控：边车在所有业务容器**之前**启动，且后续 Init 容器会等边车 started（进程运行或 startupProbe 通过）后才执行
- 生命周期受控：常驻整个 Pod 生命周期，Pod 终止时**先等业务容器全部停止，再按定义逆序关闭边车**
- 支持全部探针和 lifecycle；崩溃独立重启，不影响主容器
- Job 场景：主容器结束后边车不阻止 Job 进入完成状态

:::caution 传统边车与原生边车的本质区别
传统边车就是普通容器，靠应用层"等待脚本"协调顺序，Pod 退出时与业务容器并行终止，日志没传完就被杀是经典事故。原生边车通过 initContainers + restartPolicy: Always 获得"先启动、后终止"的顺序保证，日志收集、Service Mesh 代理、本地缓存预热等组件应优先使用它。
:::

## 五、健康检查（探针）

三种探针各司其职，**配错比不配更危险**：

| 探针 | 失败后果 | 解决的问题 |
| --- | --- | --- |
| `livenessProbe` | **重启容器** | 死锁、假死（活着但不干活） |
| `readinessProbe` | 从 Service 端点**摘除**，不重启 | 活着但暂时接不了活（加载缓存、预热中） |
| `startupProbe` | 成功前屏蔽其他探针 | 慢启动应用宽限期，避免被 liveness 误杀 |

探测方式：`httpGet`、`tcpSocket`、`exec`、`grpc`。关键参数：`initialDelaySeconds`、`periodSeconds`、`timeoutSeconds`、`failureThreshold`、`successThreshold`。

实践要点：

- 探测接口必须轻量，别把探针写成重查询，否则探针自己把服务打挂
- liveness 失败阈值与间隔组合决定"多快杀"，太敏感会造成重启风暴
- 依赖了数据库不可用就把 readiness 也搞失败是常见误配——依赖故障不该摘本实例的端点
- readiness 与 Service 强绑定：没有 Service 的裸 Pod 配 readiness 基本没意义

## 六、资源请求、限制与 QoS

### 6.1 requests 与 limits 的语义

- **requests**：调度器据此做占位预算——节点上所有 Pod 的 requests 之和不超过节点容量；同时是 cgroup 的最小保障（权重）
- **limits**：运行期天花板。CPU 超限 → CFS **限流**（表现为卡顿，不会被杀）；内存超限 → **OOM Kill**（被直接干掉）

:::caution 什么都没写的 Pod 最危险
不设 requests/limits 的 Pod 是 BestEffort，调度器无法预知它吃多少资源，节点资源紧张时第一个被驱逐。生产负载至少要设置 requests。
:::

### 6.2 QoS 三等级

| 等级 | 条件 | 资源紧张时 |
| --- | --- | --- |
| `Guaranteed` | 每个容器 CPU 和内存的 requests == limits | 最后被驱逐 |
| `Burstable` | 至少设了 request 且不全都相等 | 中间 |
| `BestEffort` | 什么都不设 | 第一个被牺牲 |

驱逐时还会参考 Pod 优先级（PriorityClass）与实际用量超出 requests 的程度。

## 七、数据挂载：volumes 与 volumeMounts

两级结构必须记住：**Pod 级声明 `spec.volumes`（定义卷），容器级 `volumeMounts`（挂到容器内路径）**。多个容器可挂同一个卷实现共享。

常用卷类型速记：

- `emptyDir`：Pod 生命周期内的临时目录（调度定节点时创建，Pod 删除即销毁），适合容器间共享临时数据、缓存。可用 `medium: Memory` 放内存（注意吃节点内存）
- `hostPath`：挂宿主机目录。方便但危险：数据不跟 Pod 走、有安全风险，CNI/kubelet 类系统组件才常用
- `configMap` / `secret`：配置与敏感信息注入，可热更新（符号链接机制）
- PV/PVC/StorageClass：持久化存储体系（另有专篇）

:::caution subPath 会禁用热更新
把 ConfigMap 挂成单个文件要用 `subPath`，但用了 subPath 之后该文件**不再跟随 ConfigMap 热更新**（卷的符号链接更新机制对 subPath 挂载无效），改配置必须重启 Pod。不用 subPath 而是挂整个目录则保留热更新能力，但挂载点会遮盖目标目录。两种方式按需取舍。
:::

Secret 还有 env 注入方式（更新后不会生效到已运行容器，重建 Pod 才生效）；挂载时注意 `defaultMode` 权限设置。

## 八、元信息注入：Downward API

解决"容器想知道自己的元信息"（Pod 名、命名空间、IP、标签、资源限额）：

- **环境变量方式**：`fieldRef` 取 metadata.name、status.podIP 等，`resourceFieldRef` 取资源限额。**启动时解析后固定不变**
- **Downward API 卷方式**：以文件形式挂载，`labels`、`annotations` 这类可变字段**支持热更新**

局限：环境变量不是所有字段都能取；取"实时变化"的信息（如 Pod IP 换了）要么靠 Downward API 卷，要么重新拉起。

## 九、Pod 主机名与 DNS

- Pod 的 hostname 默认随机。将 `hostname` + `subdomain` 拼成 `<hostname>.<subdomain>` 并配合 Headless Service（subdomain 取 Service 名），Pod 可获得稳定完整域名 `pod名.svc名.命名空间.svc.cluster.local`——这就是 **StatefulSet 稳定网络标识的底层原理**
- `dnsPolicy` 四种取值：
  - `ClusterFirst`（默认）：先走集群 DNS（CoreDNS），解析不了再转发上游
  - `Default`：直接继承节点上 `/etc/resolv.conf`
  - `None`：完全自定义，配合 `dnsConfig`
  - `ClusterFirstWithHostNet`：hostNetwork Pod 想用集群 DNS 时必须显式指定（否则 hostNetwork Pod 默认走节点 DNS）
- 排障 DNS 先看 dnsPolicy、再进容器 `nslookup`，注意 ndots:5 优化问题

## 十、安全隔离：命名空间

### 10.1 共享宿主机命名空间

| 字段 | 效果 | 典型场景 | 风险 |
| --- | --- | --- | --- |
| `hostNetwork: true` | 用宿主机网络栈 | kube-proxy、CNI 组件、需要节点级网络的应用 | 端口冲突、可见宿主机全部网络 |
| `hostPID: true` | 看到宿主机所有进程 | 节点级 Agent、进程排查 | 破坏进程隔离 |
| `hostIPC: true` | 共享宿主机 IPC | 极少用 | 破坏 IPC 隔离 |

这类"特权 Pod"必须配合 PSA（Pod Security Admission）策略与 RBAC 严格管控。

### 10.2 Pod 用户命名空间

较新版本特性：把 Pod 内的 root（uid 0）映射为宿主机上的非特权用户区间。即使容器被攻破，"容器内 root"在宿主机上也没有特权，逃逸破坏力大幅下降。这是容器安全加固的重要一环，与 rootless 容器、seccomp、AppArmor/SELinux 等构成纵深防御。

## 十一、静态 Pod

- 由 kubelet 直接监听节点上的 manifest 目录（如 `/etc/kubernetes/manifests`）拉起，**完全绕过 API Server 的管理**——API Server 挂了它们照跑
- kubelet 会为每个静态 Pod 在 API Server 创建一个**只读镜像 Pod（mirror Pod）**，让你 `kubectl get` 能看到，但删除/修改无效，只能改节点上的文件
- 经典用途：**控制平面自举**。kube-apiserver、etcd、scheduler、controller-manager 常以静态 Pod 运行，解决了"API Server 自己怎么先跑起来"的鸡生蛋问题
- kubeadm 集群的 `/etc/kubernetes/manifests/` 下就是这批清单，改控制平面配置就是改这里（kubelet 会自动生效）

## 十二、调度门控、PDB 与临时容器

### 12.1 调度门控（Scheduling Gates）

给 Pod 加 `spec.schedulingGates` 后，调度器直接无视它，直到门控被摘除才开始调度。适合"先创建、条件齐了再放行"：等外部资源、批量组队调度（与调度组/Gang 调度配合）、准入门控（准入控制器注入检查逻辑）。

### 12.2 Pod 干扰与 DisruptionBudget（PDB）

先分清两类中断：

- **非自愿中断**：节点宕机、内核 panic、资源压力驱逐——意外，PDB **防不住**但会计入预算
- **自愿中断**：kubectl drain 腾空节点、集群缩容、升级——计划内，**PDB 管的就是这类**

PDB 通过标签选择器声明"同一时刻至少保持多少可用副本"（`minAvailable` 或 `maxUnavailable`），凡是走 **Eviction API** 的驱逐（`kubectl drain` 就是）都会遵守它，资源不够时 drain 会阻塞等待而不是硬删。

:::caution PDB 不是万能保护伞
直接 `kubectl delete pod` 和删除 Deployment 这类操作**跳过 PDB 检查**；PDB 也防不住非自愿中断。滚动更新由工作负载自身的策略（maxSurge/maxUnavailable）控制，不走 PDB。PDB 的正确定位：保护集群管理员发起的自愿运维操作（drain、缩容）。
:::

### 12.3 临时容器与 kubectl debug

生产排障利器：`kubectl debug -it <pod> --image=busybox --target=<容器名>` 向运行中的 Pod 注入临时容器，可共享目标容器的进程命名空间（能看它的进程、`/proc`），容器镜像可带全套调试工具。

约束：临时容器**不能指定资源、不能配探针、注入后不可修改**，纯只读排查用途；退出后记录仍在但不重启。适用场景：精简镜像（distroless）没有 shell、需要抓包/strace 但不想改应用镜像。

## 十三、记忆锚点

- Pod 的本质：**共享命名空间的一组容器 + pause 地基**，一切网络谜团回到这一句
- 创建链四角色：**API Server（入口与数据中枢）→ etcd（唯一存储）→ Scheduler（选地）→ kubelet（落地）**，排障先定位卡在哪一段
- 探针三兄弟：**liveness 管生死、readiness 管接活、startup 管慢启动**，配错比不配更危险
- QoS 驱逐顺序：**BestEffort → Burstable → Guaranteed**，生产负载至少给 requests
- 自愿中断靠 **PDB + Eviction API** 保护，非自愿中断靠**多副本 + 反亲和 + 探针**兜底
