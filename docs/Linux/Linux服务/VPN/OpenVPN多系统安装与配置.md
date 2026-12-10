[toc]

# OpenVPN 多系统安装与配置

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';

本文记录 **OpenVPN Community Edition（社区版）** 在常见 Linux 发行版上的安装与配置，不是商业版 OpenVPN Access Server。

配置以 **OpenVPN 2.6+** 为主，使用证书双向认证、UDP、`tun` 路由模式和 `tls-crypt`。软件包来自各发行版仓库或 EPEL，具体版本以当前系统仓库为准。

:::info Rocky Linux 说明

类 CentOS 环境统一使用 **Rocky Linux**，通过 `dnf` 和 EPEL 安装 OpenVPN 2.6+。Rocky Linux 也是本文安装和 Easy-RSA 选项卡的默认系统。

:::

## 官方文档中列出的操作系统

以下是 OpenVPN 社区版官方安装文档和官方社区下载页明确提到的系统，不与商业版 Access Server 的支持清单混用：

| 文档或平台 | 官方明确提到的操作系统 | 官方安装说明 |
| --- | --- | --- |
| OpenVPN 2.x（RPM 系 Linux） | SuSE、Fedora、Red Hat 等 | 使用 RPM 或发行版对应的软件包 |
| OpenVPN 2.x（非 RPM 系 Linux） | Debian、Gentoo 等 | 使用 `apt-get`、`emerge` 等发行版包管理机制 |
| OpenVPN 3 Linux | Ubuntu、Debian、RHEL、Fedora | 使用官方 OpenVPN 3 Linux 软件包 |
| Windows | Windows 10 及之后版本，包括 Windows Server | 提供 x86-64、ARM64 和 x86 安装包 |
| macOS | macOS | 官方社区页推荐开源客户端 Tunnelblick |
| Android | Android | 官方社区页列出开源客户端 OpenVPN for Android |
| 其他操作系统 | 官方安装文档未逐项列出 | 使用通用 `./configure && make && make install`，或对应系统的 ports/packages |

:::note Rocky Linux 与官方清单的关系

官方安装文档没有单独列出 Rocky Linux 或 AlmaLinux。本文将 Rocky Linux 作为 **RHEL 兼容发行版**，使用 `dnf` 和 EPEL；这是本文的系统选择，不把它写成官方安装页逐项列出的名称。

:::

## 1. 环境规划

本文使用以下示例，实际操作时替换成自己的地址：

| 项目 | 示例值 | 说明 |
| --- | --- | --- |
| OpenVPN 公网地址 | `vpn.example.com` | 客户端连接的域名或公网 IP |
| OpenVPN 内网地址 | `192.168.10.10` | 服务端在云内网中的地址 |
| 服务端所在内网 | `192.168.10.0/24` | 需要推送给客户端访问的内网 |
| VPN 地址池 | `10.8.0.0/24` | 不能与客户端、服务端已有网段冲突 |
| 服务端虚拟地址 | `10.8.0.1` | 由 `server` 指令自动分配 |
| 监听协议与端口 | `UDP 1194` | 云安全组和本机防火墙都需要放行 |
| 第一个客户端 | `client1` | 每个客户端使用独立证书 |

:::tip 分流与全隧道

本文默认使用**分流模式**，只把 `192.168.10.0/24` 的流量送入 VPN，客户端普通上网流量仍走本地网络。需要让客户端全部流量经过 VPN 时，再启用服务端的 `redirect-gateway`。

:::

## 2. 安装 OpenVPN 和 Easy-RSA

以下命令均使用 root 用户执行；普通用户可在命令前加 `sudo`。

<Tabs groupId="os">
<TabItem value="debian" label="Debian / Ubuntu（apt）">

适用于 Debian、Ubuntu 及其他使用 `apt` 的发行版：

```shell
apt update
apt install -y openvpn easy-rsa
```

</TabItem>
<TabItem value="rocky" label="Rocky Linux（dnf）" default>

Rocky Linux 是 CentOS 停维后常用的 RHEL 兼容替代系统，类 CentOS 新部署可优先选择。OpenVPN 和 Easy-RSA 通常由 EPEL 提供：

```shell
dnf install -y epel-release
dnf install -y openvpn easy-rsa
```

</TabItem>
<TabItem value="rhel" label="Alma / CentOS Stream（dnf）">

适用于 AlmaLinux、CentOS Stream 等使用 `dnf` 的发行版：

```shell
dnf install -y epel-release
dnf install -y openvpn easy-rsa
```

</TabItem>
</Tabs>

检查版本：

```shell
openvpn --version
```

## 3. 准备 Easy-RSA 工作目录

将 Easy-RSA 的工作文件复制到独立目录，避免系统升级软件包时覆盖 PKI 文件。

<Tabs groupId="os">
<TabItem value="debian" label="Debian / Ubuntu（apt）">

```shell
mkdir -p /etc/openvpn/easy-rsa
cp -a /usr/share/easy-rsa/. /etc/openvpn/easy-rsa/
```

</TabItem>
<TabItem value="rocky" label="Rocky Linux（dnf）" default>

```shell
mkdir -p /etc/openvpn/easy-rsa
cp -a /usr/share/easy-rsa/3/. /etc/openvpn/easy-rsa/
```

如果该目录不存在，先检查软件包实际安装路径：

```shell
rpm -ql easy-rsa
```

</TabItem>
<TabItem value="rhel" label="Alma / CentOS Stream（dnf）">

```shell
mkdir -p /etc/openvpn/easy-rsa
cp -a /usr/share/easy-rsa/3/. /etc/openvpn/easy-rsa/
```

</TabItem>
</Tabs>

创建专用于运行 OpenVPN 的系统用户，并准备服务端目录：

```shell
id openvpn &>/dev/null || useradd --system --no-create-home --shell /usr/sbin/nologin openvpn
install -d -o root -g openvpn -m 750 /etc/openvpn/server
```

## 4. 创建 CA、服务端证书和 CRL

进入 Easy-RSA 工作目录，后续签发和吊销证书都在该目录执行：

```shell
cd /etc/openvpn/easy-rsa
```

### 4.1 初始化 PKI

```shell
./easyrsa init-pki
```

该命令会创建 `pki` 目录。不要对已有证书的目录重复执行，重复初始化可能破坏原有 PKI。

### 4.2 创建 CA

```shell
./easyrsa build-ca
```

按提示设置 CA 私钥密码，并将 Common Name 设置为 `OpenVPN-CA`。CA 私钥是整个证书体系的核心，生产环境应妥善保管，不建议使用 `nopass`。

### 4.3 创建服务端证书

```shell
./easyrsa build-server-full server nopass
```

这里的服务端证书名称为 `server`。`nopass` 表示服务端私钥不设置密码，便于 systemd 自动启动；CA 私钥仍然可以保持加密。

### 4.4 创建初始 CRL

CRL（证书吊销列表）用于拒绝已吊销的客户端证书。即使暂时没有吊销任何证书，也先生成一个空 CRL：

```shell
./easyrsa gen-crl
```

### 4.5 安装服务端证书文件

```shell
install -o root -g root -m 644 pki/ca.crt /etc/openvpn/server/ca.crt
install -o root -g root -m 644 pki/issued/server.crt /etc/openvpn/server/server.crt
install -o root -g root -m 600 pki/private/server.key /etc/openvpn/server/server.key
install -o root -g openvpn -m 640 pki/crl.pem /etc/openvpn/server/crl.pem
```

生成 `tls-crypt` 密钥。该密钥用于加密并认证 TLS 控制通道，服务端和所有客户端必须使用同一份：

```shell
openvpn --genkey tls-crypt /etc/openvpn/server/tc.key
chown root:root /etc/openvpn/server/tc.key
chmod 600 /etc/openvpn/server/tc.key
```

## 5. 配置 OpenVPN 服务端

创建 `/etc/openvpn/server/server.conf`：

```shell
cat > /etc/openvpn/server/server.conf <<'EOF'
# 监听地址、协议和端口
port 1194
proto udp

# 使用三层路由隧道，并固定服务端网卡名，便于配置防火墙
dev tun0
topology subnet
server 10.8.0.0 255.255.255.0

# CA、服务端证书和私钥
ca /etc/openvpn/server/ca.crt
cert /etc/openvpn/server/server.crt
key /etc/openvpn/server/server.key

# 使用 ECDH，不再生成传统 DH 参数文件
dh none

# 加密并认证控制通道
tls-crypt /etc/openvpn/server/tc.key

# OpenVPN 2.5+ 的数据通道加密算法
data-ciphers AES-256-GCM:AES-128-GCM

# 向客户端推送内网路由和 DNS，按实际环境修改
push "route 192.168.10.0 255.255.255.0"
push "dhcp-option DNS 223.5.5.5"

# 如需让客户端全部流量经过 VPN，取消下一行注释，并确保服务端已配置 NAT
;push "redirect-gateway def1 bypass-dhcp"

# 保活与状态保持
keepalive 10 120
persist-key
persist-tun

# 初始化完成后降低运行权限
user openvpn
group openvpn

# 检查证书吊销列表
crl-verify /etc/openvpn/server/crl.pem

# 仅适用于 UDP；服务端重启时通知客户端自动重连
explicit-exit-notify 1

# 最大并发客户端数
max-clients 100

# 日志级别；使用 systemd 时通过 journalctl 查看日志
verb 3
EOF
```

:::tip UDP 与 TCP

如果改成 TCP，需要同步修改客户端的 `proto`，删除服务端的 `explicit-exit-notify 1`，并把防火墙和安全组规则改为 TCP。没有特殊网络限制时优先使用 UDP。

:::

:::tip 不建议开启压缩

不要直接照搬旧配置中的 `comp-lzo` 或 `compress lz4-v2`。OpenVPN 官方文档指出，VPN 流量压缩可能引入 VORACLE 等安全风险，当前版本默认也不再压缩发送的数据。

:::

## 6. 开启路由转发与 NAT

### 6.1 开启 IPv4 转发

访问服务端身后的内网，或启用全隧道时，都需要开启转发：

```shell
cat > /etc/sysctl.d/99-openvpn.conf <<'EOF'
net.ipv4.ip_forward=1
EOF

sysctl --system
sysctl net.ipv4.ip_forward
```

正确结果应为：

```text
net.ipv4.ip_forward = 1
```

### 6.2 配置防火墙和地址转换

<Tabs>
<TabItem value="firewalld" label="Rocky Linux / Alma / CentOS Stream（firewalld）" default>

以下示例把 VPN 网卡 `tun0` 放入 trusted 区域，并允许通过公网区域进行地址转换：

```shell
systemctl enable --now firewalld

firewall-cmd --permanent --zone=public --add-port=1194/udp
firewall-cmd --permanent --zone=public --add-masquerade
firewall-cmd --permanent --zone=trusted --add-interface=tun0
firewall-cmd --reload

firewall-cmd --list-all --zone=public
firewall-cmd --list-all --zone=trusted
```

</TabItem>
<TabItem value="iptables" label="Debian / Ubuntu（iptables）">

先找出默认出口网卡：

```shell
WAN_IF=$(ip -4 route show default | awk '/^default/ {print $5; exit}')
echo "$WAN_IF"
```

确认输出是实际出口网卡，例如 `eth0` 或 `ens3`，再添加规则：

```shell
iptables -t nat -A POSTROUTING -s 10.8.0.0/24 -o "$WAN_IF" -j MASQUERADE
iptables -I FORWARD 1 -i tun0 -o "$WAN_IF" -j ACCEPT
iptables -I FORWARD 1 -i "$WAN_IF" -o tun0 -m conntrack --ctstate RELATED,ESTABLISHED -j ACCEPT
```

安装持久化工具并保存规则：

```shell
apt install -y iptables-persistent
netfilter-persistent save
```

如果系统还启用了 UFW，需要同时放行 OpenVPN 端口：

```shell
ufw allow 1194/udp
```

</TabItem>
</Tabs>

:::warning 云服务器还需要配置安全组

在云厂商安全组中放行 **UDP 1194**，来源地址尽量限制为需要连接 VPN 的公网 IP，不要长期无必要地向全网开放。服务器位于 NAT 网关或负载均衡之后时，还要配置对应的端口映射。

如果只在服务端执行 NAT，而客户端仍无法访问内网其他机器，检查内网机器的防火墙，以及回程流量是否会经过这台 OpenVPN 服务端。

:::

## 7. 启动并检查服务端

OpenVPN 官方 systemd 单元使用 `openvpn-server@实例名`。`/etc/openvpn/server/server.conf` 对应的实例名就是 `server`：

```shell
systemctl enable --now openvpn-server@server
systemctl status openvpn-server@server --no-pager
```

检查监听端口和虚拟网卡：

```shell
ss -lunp | grep 1194
ip addr show tun0
```

查看运行日志：

```shell
journalctl -u openvpn-server@server -n 100 --no-pager
```

正常日志中应出现：

```text
Initialization Sequence Completed
```

## 8. 生成客户端证书和单文件配置

下面以 `client1` 为例，将 CA、客户端证书、私钥和 `tls-crypt` 密钥全部内嵌到一个 `.ovpn` 文件中，方便分发和导入。

```shell
CLIENT=client1
SERVER_ADDR=vpn.example.com

cd /etc/openvpn/easy-rsa
./easyrsa build-client-full "$CLIENT" nopass

install -d -o root -g root -m 700 /root/openvpn-clients

cat > "/root/openvpn-clients/${CLIENT}.ovpn" <<EOF
client
dev tun
proto udp
remote ${SERVER_ADDR} 1194
resolv-retry infinite
nobind
persist-key
persist-tun
remote-cert-tls server
data-ciphers AES-256-GCM:AES-128-GCM
verb 3

<ca>
$(cat pki/ca.crt)
</ca>

<cert>
$(sed -ne '/BEGIN CERTIFICATE/,$p' "pki/issued/${CLIENT}.crt")
</cert>

<key>
$(cat "pki/private/${CLIENT}.key")
</key>

<tls-crypt>
$(cat /etc/openvpn/server/tc.key)
</tls-crypt>
EOF

chmod 600 "/root/openvpn-clients/${CLIENT}.ovpn"
```

生成的文件为：

```text
/root/openvpn-clients/client1.ovpn
```

新增其他用户时，修改 `CLIENT` 后重新执行本节的证书生成和文件组装命令即可。**每个客户端都应使用独立证书，不要共用同一个 `.ovpn` 文件，也不要为了共用证书而启用 `duplicate-cn`。**

:::danger 私钥分发安全

`.ovpn` 文件包含客户端私钥和 `tls-crypt` 密钥，必须通过与密码分离的安全渠道分发。不要上传到公共网盘、公开 Git 仓库或群聊文件，也不要在笔记中提交真实证书和私钥。

:::

## 9. 客户端连接

<Tabs>
<TabItem value="windows" label="Windows" default>

1. 安装 OpenVPN Connect 或社区版 OpenVPN GUI。
2. 将 `client1.ovpn` 导入客户端。
3. 发起连接，查看是否获得 `10.8.0.0/24` 网段地址。
4. 在命令行测试：

```powershell
ping 10.8.0.1
ping 192.168.10.10
route print
```

</TabItem>
<TabItem value="macos" label="macOS">

可使用 OpenVPN Connect 或 Tunnelblick 导入 `client1.ovpn`。连接后检查：

```shell
ifconfig
netstat -rn
ping -c 4 10.8.0.1
ping -c 4 192.168.10.10
```

macOS 的虚拟网卡通常显示为 `utunX`，不要求名称为 `tun0`。

</TabItem>
<TabItem value="linux" label="Linux">

先安装 OpenVPN，再直接测试配置：

```shell
openvpn --config client1.ovpn
```

确认可用后，可交给 systemd 管理。注意服务端下载的 `.ovpn` 在 Linux 客户端上要改成 `.conf`：

```shell
install -o root -g root -m 600 client1.ovpn /etc/openvpn/client/client1.conf
systemctl enable --now openvpn-client@client1
journalctl -u openvpn-client@client1 -n 100 --no-pager
```

</TabItem>
</Tabs>

连接成功后，客户端通常获得 `10.8.0.2` 及之后的地址。根据实际用途验证：

```shell
# 测试 OpenVPN 服务端虚拟地址
ping -c 4 10.8.0.1

# 测试服务端身后的内网地址，按实际环境修改
ping -c 4 192.168.10.10

# 查看路由是否包含服务端推送的内网网段
ip route
```

## 10. 吊销客户端证书

以吊销 `client1` 为例：

```shell
cd /etc/openvpn/easy-rsa
./easyrsa revoke client1
./easyrsa gen-crl

install -o root -g openvpn -m 640 pki/crl.pem /etc/openvpn/server/crl.pem
```

OpenVPN 会在客户端建立连接时重新读取 CRL，更新 CRL 后通常不需要重启服务。已经被吊销的客户端如果仍处于连接状态，需要立即断开时，可以重启服务，但这会同时断开其他在线客户端：

```shell
systemctl restart openvpn-server@server
```

## 11. 常见问题排查

### 11.1 服务启动失败

先看完整日志，不要只看 `systemctl status` 的最后几行：

```shell
journalctl -u openvpn-server@server -n 200 --no-pager
```

重点检查：

- 证书和密钥路径是否正确，`server.crt` 与 `server.key` 是否配对。
- `crl.pem` 是否存在，运行用户 `openvpn` 是否有读取权限。
- 是否同时配置了互相冲突的旧指令和新指令。

### 11.2 客户端一直无法建立连接

依次检查：

1. 云安全组、本机防火墙是否放行 **UDP 1194**。
2. 客户端 `remote` 是否填写服务端公网域名或公网 IP。
3. 客户端与服务端的 `proto`、端口、`tls-crypt` 密钥是否一致。
4. 客户端是否误用了 TCP 配置连接 UDP 服务。
5. 服务端日志是否出现证书验证或 CRL 错误。

### 11.3 已连接但无法访问内网

```shell
# 服务端检查转发
sysctl net.ipv4.ip_forward

# 服务端检查 NAT 与转发规则
iptables -t nat -S POSTROUTING
iptables -S FORWARD

# 服务端查看客户端推送的路由是否生效需在内网客户端上执行
ip route
```

如果只能访问 `10.8.0.1`，通常不是 TLS 问题，而是路由、NAT、FORWARD 链或内网回程路由问题。

### 11.4 客户端普通网络也经过 VPN

检查服务端是否启用了：

```text
push "redirect-gateway def1 bypass-dhcp"
```

只需要访问内网时，将该行保持注释，仅保留具体的 `push "route ..."`。

## 12. 官方参考资料

- [OpenVPN 官方安装文档](https://openvpn.net/community-docs/installing-openvpn/)
- [OpenVPN 官方社区下载页](https://openvpn.net/community/)
- [OpenVPN 3 Linux 官方文档](https://openvpn.net/community-docs/openvpn-client-for-linux/)
- [OpenVPN 官方 HOWTO](https://community.openvpn.net/HOWTO)
- [OpenVPN 官方示例：服务端配置](https://raw.githubusercontent.com/OpenVPN/openvpn/master/sample/sample-config-files/server.conf)
- [OpenVPN 官方示例：客户端配置](https://raw.githubusercontent.com/OpenVPN/openvpn/master/sample/sample-config-files/client.conf)
- [OpenVPN 官方 systemd 使用说明](https://raw.githubusercontent.com/OpenVPN/openvpn/master/distro/systemd/README.systemd)
- [OpenVPN 官方 TLS 选项说明](https://raw.githubusercontent.com/OpenVPN/openvpn/master/doc/man-sections/tls-options.rst)
- [OpenVPN 官方协议与加密选项说明](https://raw.githubusercontent.com/OpenVPN/openvpn/master/doc/man-sections/protocol-options.rst)
- [Easy-RSA 官方快速入门](https://raw.githubusercontent.com/OpenVPN/easy-rsa/master/README.quickstart.md)
