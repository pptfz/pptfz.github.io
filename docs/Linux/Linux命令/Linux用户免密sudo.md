---
title: Linux 用户免密 sudo 配置
description: 使用 visudo 和 /etc/sudoers.d，为 Rocky Linux、RHEL、Ubuntu、Debian 配置安全、可维护的免密 sudo。
---

import Tabs from '@theme/Tabs';
import TabItem from '@theme/TabItem';

# Linux 用户免密 sudo 配置

适用于 Rocky Linux、RHEL、Ubuntu、Debian 等使用 sudo 的系统。不同发行版的主要区别是默认管理组：Rocky Linux / RHEL 使用 `wheel`，Ubuntu / Debian 使用 `sudo`。

:::warning 安全提醒
`NOPASSWD: ALL` 会让对应用户或用户组无需密码即可获得 root 权限。生产环境优先只放行必要命令，并保留一个可用的 root 会话，确认新配置生效后再退出。
:::

## 1. 标准配置流程

推荐使用 `visudo` 在 `/etc/sudoers.d/` 下创建独立文件，不要直接编辑 `/etc/sudoers` 主文件。

下面以用户 `alice` 为例，配置该用户执行所有命令时免密。

<Tabs groupId="os">
  <TabItem value="rocky" label="Rocky Linux / RHEL" default>

```bash
sudo visudo -f /etc/sudoers.d/90-nopasswd-alice
```

写入：

```text
alice ALL=(ALL) NOPASSWD: ALL
```

  </TabItem>
  <TabItem value="ubuntu" label="Ubuntu / Debian">

```bash
sudo visudo -f /etc/sudoers.d/90-nopasswd-alice
```

写入：

```text
alice ALL=(ALL:ALL) NOPASSWD: ALL
```

  </TabItem>
</Tabs>

然后统一检查属主、权限和语法：

```bash
sudo chown root:root /etc/sudoers.d/90-nopasswd-alice
sudo chmod 0440 /etc/sudoers.d/90-nopasswd-alice
sudo visudo -c
```

清除当前终端的 sudo 凭据缓存，再以非交互方式验证：

```bash
sudo -k
sudo -n true && echo "免密 sudo 已生效"
```

如果仍需密码，`sudo -n true` 会直接报错，不会停在密码输入提示处。

## 2. visudo 与 sudoers.d 分别负责什么

| 项目 | 作用 |
|---|---|
| `visudo` | 加锁避免并发编辑；写入前检查语法；发现错误时允许重新编辑或放弃保存 |
| `/etc/sudoers` | 主配置文件，通常保留全局默认设置、基础规则和目录引入指令 |
| `/etc/sudoers.d/` | 存放独立策略文件，便于按用户、用户组或业务拆分、审计和自动化管理 |
| `NOPASSWD:` | 对其后的命令取消密码认证，但不等于绕过所有 PAM 账户检查 |

`/etc/sudoers` 末尾通常包含：

```text
#includedir /etc/sudoers.d
```

这里的 `#includedir` **不是普通注释**，而是 sudo 的配置指令。新版本也可以写成 `@includedir /etc/sudoers.d`。

## 3. 配置加载与生效流程

![sudoers 加载与免密生效流程](https://raw.githubusercontent.com/pptfz/piclist-images/master/img/linux-passwordless-sudo-flow.svg)

需要重点记住三条规则：

1. **目录内文件按字典序读取**，不是按数值大小读取。例如 `1_whoops` 会排在 `10_second` 后面，因此建议统一使用两位数字前缀。
2. **文件名包含 `.`，或以 `~` 结尾，会被跳过**。所以不要使用 `90-nopasswd-alice.conf` 或 `90-nopasswd-alice~`。
3. **多条规则匹配同一用户时，最后一条匹配生效**，不一定是最具体的那条。

例如：

```text
/etc/sudoers
  ├─ %sudo ALL=(ALL:ALL) ALL
  └─ #includedir /etc/sudoers.d
       └─ 90-nopasswd-alice
            └─ alice ALL=(ALL:ALL) NOPASSWD: ALL
```

`alice` 的独立规则后加载，因此最终免密。如果之后再加载一条针对 `alice` 的 `PASSWD: ALL`，免密就会被覆盖。

## 4. 不同系统的默认管理组

<Tabs groupId="os">
  <TabItem value="rocky" label="Rocky Linux / RHEL" default>

默认管理组为 `wheel`。

```bash
# 将用户加入管理组
sudo usermod -aG wheel alice

# 确认组成员
id alice
getent group wheel

# 编辑组免密规则
sudo visudo -f /etc/sudoers.d/90-nopasswd-wheel
```

写入：

```text
%wheel ALL=(ALL) NOPASSWD: ALL
```

常见日志位置：

```bash
sudo grep sudo /var/log/secure
# 使用 systemd 日志时也可以执行：
journalctl -u sudo --no-pager
```

  </TabItem>
  <TabItem value="ubuntu" label="Ubuntu / Debian">

默认管理组为 `sudo`。

```bash
# 将用户加入管理组，两种写法均可
sudo usermod -aG sudo alice
# sudo adduser alice sudo

# 确认组成员
id alice
getent group sudo

# 编辑组免密规则
sudo visudo -f /etc/sudoers.d/90-nopasswd-sudo
```

写入：

```text
%sudo ALL=(ALL:ALL) NOPASSWD: ALL
```

常见日志位置：

```bash
sudo grep sudo /var/log/auth.log
# 使用 systemd 日志时也可以执行：
journalctl -u sudo --no-pager
```

  </TabItem>
</Tabs>

用户加入新组后，需要重新登录，或在新会话中使用 `newgrp <组名>`，组权限才会生效。

## 5. 常用配置场景

### 5.1 自定义用户组全部免密

相比直接放开整个 `sudo` 或 `wheel` 组，自定义组的影响范围更明确：

```bash
sudo groupadd nopasswd-ops
sudo usermod -aG nopasswd-ops alice
sudo usermod -aG nopasswd-ops bob
sudo visudo -f /etc/sudoers.d/90-nopasswd-ops
```

写入：

```text
%nopasswd-ops ALL=(ALL:ALL) NOPASSWD: ALL
```

检查：

```bash
id alice
sudo -l -U alice
```

如果某个组内用户仍需输入密码，可在后面增加更晚匹配的规则：

```text
%nopasswd-ops ALL=(ALL:ALL) NOPASSWD: ALL
bob ALL=(ALL:ALL) PASSWD: ALL
```

### 5.2 只对指定命令免密

这是生产环境更推荐的方式：

```bash
sudo visudo -f /etc/sudoers.d/90-cmd-alice
```

写入：

```text
alice ALL=(ALL:ALL) NOPASSWD: \
    /usr/bin/systemctl restart nginx, \
    /usr/bin/systemctl reload nginx, \
    /usr/bin/systemctl status nginx, \
    /usr/bin/tail -n 100 /var/log/nginx/error.log
```

命令必须写绝对路径，可用 `command -v systemctl` 或 `command -v tail` 确认。

参数匹配规则：

```text
/usr/bin/systemctl restart nginx      精确匹配该命令和参数
/usr/bin/systemctl restart *          允许 restart 后带任意参数
/usr/bin/systemctl ""                 只允许不带参数执行
/usr/bin/systemctl                    允许带任意参数，权限最宽，慎用
```

### 5.3 部分命令免密，其余命令仍需密码

```text
alice ALL=(ALL:ALL) ALL
alice ALL=(ALL:ALL) NOPASSWD: /usr/bin/systemctl restart nginx
```

顺序不能写反。后一条匹配会覆盖前一条匹配；如果最后的规则重新变成 `PASSWD:` 或普通 `ALL`，对应命令就会再次要求密码。

### 5.4 使用别名组织复杂规则

```text
User_Alias  OPS = alice, bob
Host_Alias  WEB = web01, web02
Runas_Alias APP = nginx, www-data
Cmnd_Alias  WEBCTL = /usr/bin/systemctl restart nginx, \
                     /usr/bin/systemctl reload nginx, \
                     /usr/bin/systemctl status nginx

OPS WEB = (APP) NOPASSWD: WEBCTL
```

这表示 `alice` 和 `bob` 只能在 `web01`、`web02` 上，以 `nginx` 或 `www-data` 身份免密执行 `WEBCTL` 中的命令。

## 6. 权限与文件命名

推荐标准：

```text
/etc/sudoers.d/                 root:root  0750
/etc/sudoers.d/90-nopasswd-*    root:root  0440
```

需要区分“发行版推荐值”和“sudo 能否接受”：

- `0440` 是常见发行版默认权限和安全基线惯例，推荐统一使用。
- `0400`、`0600` 通常也能通过 sudo 校验，但不符合常见的只读审计惯例。
- `0644` 没有组或其他用户写权限，部分版本可能接受，但会暴露策略内容，不建议使用。
- `0664`、`0666`、`0777` 等给组或其他用户写权限的配置会被拒绝。

文件命名建议：

| 规则 | 正确示例 | 错误示例 |
|---|---|---|
| 文件名不含 `.` | `90-nopasswd-alice` | `90-nopasswd-alice.conf` |
| 不以 `~` 结尾 | `90-nopasswd-alice` | `90-nopasswd-alice~` |
| 使用统一长度的数字前缀 | `10-base`、`90-nopasswd-alice` | `1-base`、`10-users` 混用 |

`90-` 只是便于排序的命名惯例，没有特殊功能。它的作用是让本地策略排在基础规则之后，减少被意外覆盖的概率。

另外，`sudo visudo -c` 不指定文件路径时，还会检查 sudoers 文件的属主和权限；只用 `visudo -cf <文件>` 时，主要针对指定文件做检查，不能替代完整检查。

## 7. 免密与凭据缓存不是一回事

| 机制 | 含义 |
|---|---|
| `NOPASSWD:` | 匹配到的命令始终不需要密码 |
| 凭据缓存 | 输入过一次密码后，在一段时间内再次执行 sudo 不再提示 |

凭据缓存可以通过 `Defaults timestamp_timeout` 调整，但它不能替代 `NOPASSWD`：

```text
Defaults timestamp_timeout=5
```

常用缓存操作：

```bash
sudo -v    # 验证并刷新缓存，不执行其他命令
sudo -k    # 使当前会话的缓存失效
sudo -K    # 删除该用户的全部缓存凭据
sudo -n true  # 非交互验证；需要密码时直接失败
```

## 8. Ansible 幂等配置

```yaml
- name: Configure passwordless sudo for ops group
  ansible.builtin.copy:
    dest: /etc/sudoers.d/90-nopasswd-ops
    content: "%nopasswd-ops ALL=(ALL:ALL) NOPASSWD: ALL\n"
    owner: root
    group: root
    mode: "0440"
    validate: visudo -cf %s
```

`validate` 会先检查待写入的临时文件，语法不通过就不替换目标文件，避免把错误配置直接写入生产主机。

## 9. 验证与排错

### 9.1 常用检查命令

```bash
# 查看用户所属组
id alice

# 查看用户最终匹配的 sudo 规则
sudo -l -U alice

# 查看独立配置文件及其顺序
ls -1 /etc/sudoers.d/

# 检查属主和权限
ls -ld /etc/sudoers.d
ls -l /etc/sudoers /etc/sudoers.d/

# 全量语法、属主和权限检查
sudo visudo -c

# 清除缓存后验证免密
sudo -k
sudo -n true
```

### 9.2 常见问题

| 现象 | 常见原因 | 处理方法 |
|---|---|---|
| 配置了 `NOPASSWD` 仍要求密码 | 后面的匹配规则覆盖了免密规则 | 用 `sudo -l -U alice` 检查最终规则，并核对文件加载顺序 |
| 配置文件完全未生效 | 文件名含 `.` 或以 `~` 结尾 | 重命名为 `90-nopasswd-alice` 这类名称 |
| 加入管理组后仍无权限 | 当前会话尚未刷新组信息 | 重新登录，或使用 `newgrp sudo` / `newgrp wheel` |
| 提示 `world writable` 或 `group writable` | 文件或目录开放了写权限 | 文件改为 `0440`，目录改为 `0750`，属主改为 `root:root` |
| 提示 `syntax error near line N` | 规则语法错误 | 使用 `visudo` 重新编辑；不要选择强制保存错误配置 |
| 自动化脚本卡在密码输入 | sudo 正在等待交互输入 | 脚本中使用 `sudo -n`，让它明确失败并输出错误 |

### 9.3 配置写坏后的处理

1. **不要关闭现有的 root 会话**，先在其他终端验证。
2. 如果普通用户已无法使用 sudo，但仍有 root 会话，直接用 `visudo` 修复。
3. 如果系统提供受控的管理员会话，可尝试 `pkexec visudo`。
4. 云服务器或虚拟机无法恢复时，使用平台提供的 VNC、单用户模式或救援模式修复。

## 10. 安全建议

1. 优先放行具体命令，避免长期使用 `NOPASSWD: ALL`。
2. 不要把 `sh`、`bash`、`su`、`sudo`、`vi`、`vim`、`less`、`find`、`awk`、`python`、`perl`、`tar`、`git` 等容易获得交互 shell 或执行其他命令的工具加入免密白名单。
3. 不要使用“允许 `ALL`，再用 `!` 排除危险命令”的方式替代最小权限配置，这类排除可能被复制程序、符号链接或其他执行路径绕过。
4. 命令使用绝对路径，参数尽量固定，谨慎使用 `*`。
5. 修改后必须执行 `visudo -c`，并用 `sudo -k && sudo -n true` 验证。
6. 保留 sudo 日志并定期审计；开启输入、输出日志前注意其中可能包含密码等敏感信息。

## 参考资料

- [sudo 官方手册：visudo(8)](https://www.sudo.ws/docs/man/visudo.man/)
- [sudo 官方手册：sudoers(5)](https://www.sudo.ws/docs/man/sudoers.man/)
- [sudo 官方手册：sudo(8)](https://www.sudo.ws/docs/man/sudo.man/)
- [Ubuntu Server 官方文档：用户管理](https://ubuntu.com/server/docs/how-to/security/user-management/)

本机也可以用 `man visudo`、`man sudoers`、`man sudo` 查阅与当前安装版本完全匹配的手册。
