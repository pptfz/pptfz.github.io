#!/usr/bin/env bash
# Kubernetes 完全离线部署入口：准备资源、安装 Ansible、检查配置并执行 playbook。
# Ubuntu/Debian 的 sh 通常是 dash；即使用户执行 sh k8s-offline-deploy.sh，也先切换到 Bash。
# 这段引导只使用 POSIX 语法，必须在任何 Bash 选项、数组和 [[ ... ]] 之前执行。
if [ -z "${BASH_VERSION:-}" ]; then
  if command -v bash >/dev/null 2>&1; then
    exec bash "$0" "$@"
  fi
  printf '\n错误：本脚本需要 Bash，但当前系统未找到 bash。请安装 bash 后重试。\n' >&2
  exit 1
fi
set -Eeuo pipefail
shopt -s nullglob

DEPLOY=false
UNINSTALL=false
ASK_BECOME_PASS=false
# 需要密码的 sudo 统一由 -K/--ask-become-pass 开启；NOPASSWD 和 root 直连不传该参数。
# 数组只附加到真正提权的 ad-hoc 命令与正式 playbook，不给 ping/语法检查增加无谓提示。
ANSIBLE_BECOME_ARGS=()
SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
WORK_DIR=""
ARCHIVE_DIR=""
PACKAGE_ARCHIVE=""
IMAGE_ARCHIVE=""
BUNDLE_ARCHIVE=""
BUNDLE_EXTRACT_DIR=""
RESOURCE_DIR=""
STAGING_DIR=""
K8S_VERSION=""
PACKAGE_TARGET=""
K8S_MINOR=""
PACKAGE_ARCH=""
PAUSE_VERSION=""
# 本次运行是否刚从整合包同步出 inventory.ini 模板（用于跳过首次执行的覆盖确认误报）
INVENTORY_FROM_BUNDLE=false

log() { printf '\n>>> %s\n' "$*"; }
warn() { printf '\n警告：%s\n' "$*" >&2; }
die() { printf '\n错误：%s\n' "$*" >&2; exit 1; }

# warn_clock_skew 本机时钟慢于压缩包内 mtime 时给出一次性提醒（根因比刷屏警告重要）。
warn_clock_skew() {
  local seconds="$1" days
  days=$((seconds / 86400))
  printf '\n警告：检测到本机系统时间早于压缩包内文件时间戳，最大相差约 %s 秒（约 %s 天）\n' "$seconds" "$days" >&2
  printf '>>> 这通常说明本机时钟不准。kubeadm 签发的证书默认有效期 1 年，时钟偏差过大会导致\n' >&2
  printf '>>> 证书"尚未生效/已过期"、etcd 租约与 token 校验异常，集群可能起不来。\n' >&2
  printf '>>> 建议先校时再继续部署：timedatectl set-ntp true\n' >&2
  printf '>>> 离线环境手动设置：timedatectl set-time "YYYY-MM-DD HH:MM:SS"（或 chronyc makestep）\n' >&2
}

# tar_extract 解压并捕获 stderr：过滤逐文件的 "is N s in the future" 刷屏，
# 汇总成一条时钟偏差警告；其余真实错误原样输出，退出码保持不变。
tar_extract() {
  local archive="$1" dest="$2" err_file rc=0 max_skew=0 line skew
  err_file="$(mktemp)"
  tar -xzf "$archive" -C "$dest" 2>"$err_file" || rc=$?
  while IFS= read -r line; do
    case "$line" in
      *"in the future"*)
        skew="${line##* is }"
        skew="${skew%% s in the future}"
        skew="${skew%%.*}"
        [[ "$skew" =~ ^[0-9]+$ ]] || skew=0
        if ((skew > max_skew)); then
          max_skew="$skew"
        fi
        ;;
      *)
        printf '%s\n' "$line" >&2
        ;;
    esac
  done <"$err_file"
  rm -f "$err_file"
  if ((max_skew > 0)); then
    warn_clock_skew "$max_skew"
  fi
  return "$rc"
}

# 分隔线用加粗突出（管道中运行时自动关闭颜色避免乱码）
if [[ -t 1 ]]; then
  BOLD=$'\e[1m'
  RESET=$'\e[0m'
else
  BOLD=""
  RESET=""
fi

confirm_overwrite() {
  local path="$1"
  local answer=""
  while true; do
    printf '\n检测到同名路径：%s\n是否覆盖？输入 y 使用新内容替换，回车/n 保留原文件 [y/N]: ' "$path"
    if ! IFS= read -r answer; then
      printf '\n'
      return 1
    fi
    case "$answer" in
      [yY]|[yY][eE][sS]) return 0 ;;
      [nN]|[nN][oO]|"") return 1 ;;
      *) printf '请输入 y 或 n\n' ;;
    esac
  done
}

# ==================== 离线时钟校正 ====================
# 内网机器没有 NTP 可用，时钟常常停在错误时间。kubeadm 签发的证书默认有效期 1 年，
# 时钟偏差过大会导致证书“尚未生效/已过期”、etcd 租约与 token 校验异常，集群起不来。
# 参考时间取离线包自身（打包/上传时保留的 mtime），无需联网即可判断本机时钟是否偏慢。
# 可用环境变量：
#   K8S_OFFLINE_SKIP_TIME_SYNC=1     完全跳过时钟校正与节点一致性检查
#   K8S_OFFLINE_CLOCK_TOLERANCE=秒   允许偏差，默认 60
CLOCK_TOLERANCE="${K8S_OFFLINE_CLOCK_TOLERANCE:-60}"
CLOCK_SYNC_DONE=false

# file_mtime 输出文件 mtime 的秒级时间戳（兼容 GNU stat 与 BSD/macOS stat），失败输出 0。
file_mtime() {
  local f="$1" ts
  ts="$(stat -c %Y "$f" 2>/dev/null)" || ts="$(stat -f %m "$f" 2>/dev/null)" || ts=0
  [[ "$ts" =~ ^[0-9]+$ ]] || ts=0
  printf '%s' "$ts"
}

# fmt_epoch 把秒级时间戳格式化为 "YYYY-MM-DD HH:MM:SS"（兼容 GNU date -d 与 BSD date -r）。
fmt_epoch() {
  local ts="$1" out
  out="$(date -d "@$ts" '+%Y-%m-%d %H:%M:%S' 2>/dev/null)" \
    || out="$(date -r "$ts" '+%Y-%m-%d %H:%M:%S' 2>/dev/null)" \
    || out="$ts"
  printf '%s' "$out"
}

# reference_time 输出参考时间戳：离线包、部署脚本、已解压 offline-packages.yaml 的 mtime 最大值。
reference_time() {
  local newest=0 ts f
  local candidates=(
    "$SCRIPT_DIR"/k8s-offline-deploy.sh
    "$SCRIPT_DIR"/k8s-offline-*.tar.gz
    "$SCRIPT_DIR"/archives/*/k8s-offline-*.tar.gz
    "$PWD"/k8s-offline-*.tar.gz
    "$PWD"/archives/*/k8s-offline-*.tar.gz
    "${WORK_DIR:-/nonexistent}"/k8s-offline-*.tar.gz
    "${WORK_DIR:-/nonexistent}/k8s-offline-deploy.sh"
    "${RESOURCE_DIR:-/nonexistent}/offline-packages.yaml"
  )
  for f in "${candidates[@]}"; do
    [[ -e "$f" ]] || continue
    ts="$(file_mtime "$f")"
    if ((ts > newest)); then
      newest="$ts"
    fi
  done
  printf '%s' "$newest"
}

# set_system_time 设置本机时间：优先 systemd-timedated，回退 date -s；
# 离线环境下 NTP 本来同步不到，先关掉避免时间被错误源拉回。
# 返回非 0 表示没有权限或设置失败（调用方负责提示）。
set_system_time() {
  local target="$1" human
  human="$(fmt_epoch "$target")"
  [[ -n "$human" ]] || return 1
  if ((EUID == 0)); then
    if command -v timedatectl >/dev/null 2>&1; then
      timedatectl set-ntp false >/dev/null 2>&1 || true
      timedatectl set-time "$human" >/dev/null 2>&1 && return 0
    fi
    date -s "$human" >/dev/null 2>&1 && return 0
    return 1
  fi
  command -v sudo >/dev/null 2>&1 || return 1
  # 先让 sudo 的密码提示直接显示在终端，再执行静默校时命令；否则后面的 >/dev/null
  # 会把密码提示也吞掉。非交互场景禁止等待密码，只接受 NOPASSWD 或已缓存凭据。
  if [[ -t 0 ]]; then
    sudo -v || return 1
  else
    sudo -n true >/dev/null 2>&1 || return 1
  fi
  if command -v timedatectl >/dev/null 2>&1; then
    sudo timedatectl set-ntp false >/dev/null 2>&1 || true
    sudo timedatectl set-time "$human" >/dev/null 2>&1 && return 0
  fi
  sudo date -s "$human" >/dev/null 2>&1
}

# ensure_clock 检查并校正控制机时钟：偏慢超过容忍值时提示并校正
# （交互终端询问；非交互且偏差 ≥1 天时自动校正，偏差不足 1 天只警告不擅自改时间）。
ensure_clock() {
  if [[ "${K8S_OFFLINE_SKIP_TIME_SYNC:-}" == "1" ]]; then
    log "已按 K8S_OFFLINE_SKIP_TIME_SYNC=1 跳过时钟校正"
    return
  fi
  local ref now diff human_ref answer
  ref="$(reference_time)"
  if ! [[ "$ref" =~ ^[0-9]+$ ]] || ((ref == 0)); then
    warn "无法从离线包确定参考时间，跳过控制机时钟检查"
    return
  fi
  now="$(date +%s)"
  diff=$((ref - now))
  if ((diff < 0)); then
    diff=0
  fi
  if ((diff <= CLOCK_TOLERANCE)); then
    log "控制机时钟正常（与离线包时间戳相差 ${diff} 秒）"
    CLOCK_SYNC_DONE=true
    return
  fi

  human_ref="$(fmt_epoch "$ref")"
  warn "控制机时钟偏慢：当前 $(date '+%Y-%m-%d %H:%M:%S')，离线包时间戳 ${human_ref}，相差 $((diff / 86400)) 天 $(((diff % 86400) / 3600)) 小时"
  printf '>>> 离线环境没有 NTP，kubeadm 证书（默认 1 年有效期）在时钟偏差过大时会“尚未生效/已过期”。\n' >&2

  answer="y"
  if [[ -t 0 ]]; then
    printf '是否把控制机时间校正为离线包时间戳 %s？[Y/n]: ' "$human_ref" >&2
    IFS= read -r answer || answer="n"
    case "$answer" in
      ""|[yY]|[yY][eE][sS]) answer="y" ;;
      *) answer="n" ;;
    esac
  elif ((diff < 86400)); then
    answer="n"
  fi

  if [[ "$answer" != "y" ]]; then
    warn "已跳过控制机时间校正；若后续 kubeadm 报证书“尚未生效/已过期”，请手动执行：timedatectl set-time \"${human_ref}\""
    return
  fi

  if ! set_system_time "$ref"; then
    die "校正控制机时间失败（需要 root 或 sudo）。请手动执行：timedatectl set-time \"${human_ref}\" 或 date -s \"${human_ref}\"，再重跑本脚本"
  fi
  now="$(date +%s)"
  if ((ref - now > CLOCK_TOLERANCE)); then
    die "时间校正后仍比离线包时间戳慢 $((ref - now)) 秒，请检查是否有 NTP/chrony 在回拨时间（可执行 timedatectl set-ntp false 后重试）"
  fi
  log "控制机时间已校正为 $(date '+%Y-%m-%d %H:%M:%S')"
  CLOCK_SYNC_DONE=true
}

# check_node_clocks 部署前校验各节点时钟与控制机一致；偏差超限的节点统一校正为控制机时间。
# 节点间时钟不一致会导致 etcd 租约、TLS 证书校验与 token 校验异常。
check_node_clocks() {
  if [[ "${K8S_OFFLINE_SKIP_TIME_SYNC:-}" == "1" ]]; then
    log "已按 K8S_OFFLINE_SKIP_TIME_SYNC=1 跳过节点时钟一致性检查"
    return
  fi
  log "检查各节点时钟与控制机的一致性（允许偏差 ${CLOCK_TOLERANCE} 秒）"
  local out now line host ts skew answer target_human limit attempt
  local re='^([^[:space:]|]+)[[:space:]]*\|[[:space:]]*(CHANGED|SUCCESS|OK)[^|]*\|[[:space:]]*rc=0[[:space:]]*\|[[:space:]]*([0-9]+)'
  local bad_hosts=()
  now="$(date +%s)"
  for attempt in 1 2; do
    bad_hosts=()
    if ! out="$(run_ansible ansible all -i inventory.ini -m shell -a 'date +%s' -e ansible_become=false -o 2>&1)"; then
      warn "采集节点时间失败，跳过时钟一致性检查：${out}"
      return
    fi
    while IFS= read -r line; do
      [[ "$line" =~ $re ]] || continue
      host="${BASH_REMATCH[1]}"
      ts="${BASH_REMATCH[3]}"
      skew=$((ts - now))
      if ((skew < 0)); then
        skew=$((-skew))
      fi
      if ((skew > CLOCK_TOLERANCE)); then
        printf '    %s 偏差 %s 秒（节点时间 %s）\n' "$host" "$skew" "$(fmt_epoch "$ts")" >&2
        bad_hosts+=("$host")
      fi
    done <<<"$out"

    if ((${#bad_hosts[@]} == 0)); then
      break
    fi
    if ((attempt == 2)); then
      break
    fi

    warn "发现 ${#bad_hosts[@]} 个节点时钟与控制机不一致：${bad_hosts[*]}"
    answer="y"
    if [[ -t 0 ]]; then
      printf '是否把这些节点时间统一校正为控制机时间 %s？[Y/n]: ' "$(date '+%Y-%m-%d %H:%M:%S')" >&2
      IFS= read -r answer || answer="n"
      case "$answer" in
        ""|[yY]|[yY][eE][sS]) answer="y" ;;
        *) answer="n" ;;
      esac
    fi
    if [[ "$answer" != "y" ]]; then
      warn "已跳过节点时间校正；节点间时钟不一致可能导致 etcd/TLS 异常"
      return
    fi

    target_human="$(date '+%Y-%m-%d %H:%M:%S')"
    limit="$(IFS=,; printf '%s' "${bad_hosts[*]}")"
    log "统一校正节点时间：${limit}"
    if ! run_ansible ansible "$limit" -i inventory.ini -m shell -a "date -s '${target_human}'" -b "${ANSIBLE_BECOME_ARGS[@]}" 2>&1 | sed 's/^/    /'; then
      warn "自动校正失败（需要节点 root 权限或 become）。请手动在对应节点执行：date -s \"${target_human}\""
    fi
    sleep 1
    now="$(date +%s)"
  done

  if ((${#bad_hosts[@]} > 0)); then
    die "以下节点时钟仍与控制机不一致（超过 ${CLOCK_TOLERANCE} 秒）：${bad_hosts[*]}
请先手动校时（在对应节点执行 date -s \"$(date '+%Y-%m-%d %H:%M:%S')\"），或设置 K8S_OFFLINE_SKIP_TIME_SYNC=1 跳过本检查后继续"
  fi
  log "所有节点时钟与控制机一致"
}

usage() {
  cat <<'EOF'
用法：
  bash k8s-offline-deploy.sh             准备资源、离线安装 Ansible、生成机器清单模板
  bash k8s-offline-deploy.sh --deploy    检查配置并执行 Ansible 部署
  bash k8s-offline-deploy.sh --uninstall 完全卸载：撤销部署做过的全部操作
  bash k8s-offline-deploy.sh --deploy -K 普通用户 SSH + 需要密码的 sudo（交互询问提权密码）
  bash k8s-offline-deploy.sh -h          显示本帮助

典型流程：
  1. 上传三个文件到服务器同一目录：整合包 k8s-offline-bundle-*.tar.gz、
     对应 .sha256、本脚本（单包部署则上传安装包+镜像包两个 tar.gz 及 .sha256）
  2. 第一次执行：bash k8s-offline-deploy.sh
     校验 SHA256 → 解压整合包（约 1-5 分钟）→ 离线安装 Ansible 到虚拟环境
     k8s-ansible-venv/ → 生成 inventory.ini 模板
  3. 编辑 inventory.ini：替换示例 IP 为实际节点 IP（10.x/192.168.x），
     按实际节点增删行。生产环境推荐普通用户密钥 SSH + sudo，无需开放 root 远程登录；
     在 [k8s_cluster:vars] 配置 ansible_user，NOPASSWD sudo 直接部署，密码 sudo 加 -K。
  4. 核对 group_vars/all.yml：offline_mode: true 及组件版本
  5. 正式部署：bash k8s-offline-deploy.sh --deploy
     SSH 连通性检查 → root/sudo 提权检查 → playbook 语法检查 → 执行 ansible-playbook
  6. 部署完成后在 master 节点执行：
     sudo kubectl --kubeconfig /etc/kubernetes/admin.conf get nodes -o wide

完全卸载（不恢复虚拟机快照的前提下重新验证一次完整安装）：
  bash k8s-offline-deploy.sh --uninstall
  前置条件：把含卸载功能的整合包、本脚本放在同一目录（覆盖旧文件），.sha256 可选；
  部署目录里保留部署时用的 inventory.ini（卸载靠它定位节点，不会被模板覆盖）。
  执行时只从整合包读取部署脚本与 playbook（跳过约 1GB 的安装包与镜像包，不做 sha256 校验）。
  全程无交互确认：不覆盖 k8s-pkgs、不重新生成 inventory.ini、不校正任何时钟。
  会移除 k8s 三件套、containerd、runc、nerdctl、buildkit、CNI 插件及其数据目录，
  还原 /etc/hosts、/etc/fstab 的 swap 行、SELinux 配置、内核模块与 sysctl 配置、
  /root/.kube、/root/.bashrc 中的 kubectl 补全块，并删除节点上的安装包中转目录。
  卸载可重复执行；每台节点最后会做一次残留检查，未清干净会明确报出残留项。
  行为开关在 group_vars/all.yml：
    uninstall_remove_system_pkgs  是否连同离线包安装的系统包一起卸载（默认 false）
    uninstall_selinux_mode        /etc/selinux/config 写回什么值（默认 enforcing）
    uninstall_restore_firewall    是否恢复 firewalld / ufw（默认 false，避免切断 Ansible 连接）
  无法撤销的三项：主机名、系统时间、SELinux 运行态（配置已写回，需重启才彻底生效）。

重复执行说明（两种模式均支持）：
  重跑时自动检测已完成步骤并跳过：k8s-pkgs/ 已就位且版本一致时跳过解压
  （秒级），venv 已就位时跳过 Ansible 安装。首次运行或版本不一致走完整流程。
  如需强制重新解压：删除 k8s-pkgs/ 目录后重跑。
  中断的解压临时目录（k8s-pkgs-tmp.*/k8s-bundle-tmp.*）退出时自动清理。

压缩包位置：
  自动检查脚本所在目录、当前目录、两者的 archives/，以及下一级
  k8s-offline-packages-*-linux-* 版本归档目录。
  通常将本脚本和一个整合包（或两个单独包）及对应 .sha256 放在同一目录即可。

可选环境变量：
  K8S_OFFLINE_DIR=/实际目录  显式指定部署目录，跳过其他位置的自动查找。
  K8S_OFFLINE_SKIP_TIME_SYNC=1     跳过时钟校正与节点时钟一致性检查（不建议）
  K8S_OFFLINE_CLOCK_TOLERANCE=秒   时钟允许偏差，默认 60

提权说明：
  所有安装/卸载 play 均已启用 become，默认通过 sudo 切换到 root。
  普通用户 NOPASSWD sudo 或 root 直连无需额外参数；sudo 需要密码时加 -K。
  -K 只处理节点 sudo 密码，不代替 SSH 认证；生产环境仍推荐使用 SSH 密钥。

离线时钟说明：
  内网机器没有 NTP，本脚本以离线包自身时间戳为参考校正控制机时间，
  并在 --deploy 前统一各节点时间；偏差过大会导致 kubeadm 证书异常。
EOF
}

cleanup() {
  if [[ -n "$STAGING_DIR" && -d "$STAGING_DIR" && "$STAGING_DIR" == "$WORK_DIR"/k8s-pkgs-tmp.* ]]; then
    rm -rf -- "$STAGING_DIR"
  fi
  if [[ -n "$BUNDLE_EXTRACT_DIR" && -d "$BUNDLE_EXTRACT_DIR" && "$BUNDLE_EXTRACT_DIR" == "$WORK_DIR"/k8s-bundle-tmp.* ]]; then
    rm -rf -- "$BUNDLE_EXTRACT_DIR"
  fi
}
trap cleanup EXIT

while (($#)); do
  case "$1" in
    --deploy) DEPLOY=true ;;
    --uninstall) UNINSTALL=true ;;
    -K|--ask-become-pass) ASK_BECOME_PASS=true; ANSIBLE_BECOME_ARGS=(--ask-become-pass) ;;
    -h|--help) usage; exit 0 ;;
    *) usage >&2; die "不支持参数：$1" ;;
  esac
  shift
done

if [[ "$DEPLOY" == true && "$UNINSTALL" == true ]]; then
  die "--deploy 与 --uninstall 不能同时指定：先卸载再部署请分两次执行"
fi

# 在同一候选目录中配对安装包和镜像包，避免从不同版本目录各取一个。
try_archive_dir() {
  local dir="$1"
  local packages=("$dir"/k8s-offline-packages-*.tar.gz)
  local images=("$dir"/k8s-accelerated-images-linux-*.tar.gz)
  local bundles=("$dir"/k8s-offline-bundle-*.tar.gz)

  PACKAGE_ARCHIVE=""
  IMAGE_ARCHIVE=""
  BUNDLE_ARCHIVE=""
  # 整合包优先：bundle 内嵌【本次打包时的最新 playbook 与部署脚本】，而单包不含这两样。
  # 若目录里同时存在整合包和两个单包却优先用单包，prepare_bundle 会被跳过，
  # 结果是资源是新的、playbook 却是部署目录里的旧版（历史上正是这样踩过坑）。
  if ((${#bundles[@]} > 1)); then
    die "$dir 中有多个整合包，请只保留本次要安装的版本"
  elif ((${#bundles[@]} == 1)); then
    BUNDLE_ARCHIVE="${bundles[0]}"
    if ((${#packages[@]} || ${#images[@]})); then
      log "检测到整合包与单包同时存在：优先使用整合包 $(basename -- "${bundles[0]}")（内含最新 playbook/部署脚本），同目录的单包本次忽略"
    fi
  elif ((${#packages[@]} == 1 && ${#images[@]} == 1)); then
    PACKAGE_ARCHIVE="${packages[0]}"
    IMAGE_ARCHIVE="${images[0]}"
  elif ((${#packages[@]} || ${#images[@]})); then
    local missing=""
    if ((${#packages[@]} == 1 && ${#images[@]} == 0)); then
      missing="镜像包 k8s-accelerated-images-linux-<架构>.tar.gz（含 K8s 组件镜像，按 master/node 分包）"
    elif ((${#packages[@]} == 0 && ${#images[@]} == 1)); then
      missing="安装包 k8s-offline-packages-<目标系统>-<K8s版本>-linux-<架构>.tar.gz（含 containerd/runc/CNI/Ansible 离线包）"
    elif ((${#packages[@]} > 1 || ${#images[@]} > 1)); then
      missing="目录中存在多个版本的压缩包，请只保留本次要安装的一套"
    fi
    die "压缩包不完整：$dir 中有安装包/镜像包其中一类，但缺少另一类。
缺少：${missing}
说明：安装包和镜像是两个独立的压缩包，不会互相包含；
     也可以只上传一个 k8s-offline-bundle-*.tar.gz 整合包（内部才同时包含两个单包）。
请从 output/archives/<版本归档目录>/ 把缺少的压缩包和 .sha256 一起上传到本目录后重新执行。"
  else
    return 1
  fi

  ARCHIVE_DIR="$dir"
  if [[ "$(basename -- "$dir")" == "archives" ]]; then
    WORK_DIR="$(dirname -- "$dir")"
  elif [[ "$(basename -- "$dir")" == k8s-offline-packages-* ]]; then
    # 版本归档目录用于存放压缩包，部署资源放到其上级（archives 外）目录。
    if [[ "$(basename -- "$(dirname -- "$dir")")" == "archives" ]]; then
      WORK_DIR="$(dirname -- "$(dirname -- "$dir")")"
    else
      WORK_DIR="$(dirname -- "$dir")"
    fi
  else
    WORK_DIR="$dir"
  fi
  RESOURCE_DIR="$WORK_DIR/k8s-pkgs"
  return 0
}

locate_archives() {
  local bases=()
  local base dir
  local dirs=()
  if [[ -n "${K8S_OFFLINE_DIR:-}" ]]; then
    bases=("${K8S_OFFLINE_DIR}")
  else
    bases=("$SCRIPT_DIR" "$PWD")
  fi

  local seen=""
  for base in "${bases[@]}"; do
    [[ -d "$base" ]] || continue
    base="$(cd -- "$base" && pwd -P)"
    dirs=()
    for dir in "$base" "$base/archives" "$base"/k8s-offline-packages-*/ "$base"/archives/k8s-offline-packages-*/; do
      [[ -d "$dir" ]] && dirs+=("${dir%/}")
    done
    for dir in "${dirs[@]}"; do
      [[ ":$seen:" == *":$dir:"* ]] && continue
      seen="${seen:+$seen:}$dir"
      if try_archive_dir "$dir"; then
        log "找到离线压缩包：$ARCHIVE_DIR"
        return
      fi
    done
  done
  die "未找到离线压缩包。请将脚本与一个整合包或两个单独包放在同一目录，或从压缩包所在目录执行"
}

verify_checksum() {
  local archive="$1"
  local checksum="${archive}.sha256"
  if [[ ! -f "$checksum" ]]; then
    warn "缺少 $(basename -- "$checksum")，跳过完整性校验；建议连同 .sha256 一起上传"
    return
  fi
  log "校验 $(basename -- "$archive")"
  if command -v sha256sum >/dev/null 2>&1; then
    (cd -- "$ARCHIVE_DIR" && sha256sum -c "$(basename -- "$checksum")")
  elif command -v shasum >/dev/null 2>&1; then
    (cd -- "$ARCHIVE_DIR" && shasum -a 256 -c "$(basename -- "$checksum")")
  else
    die "系统没有 sha256sum 或 shasum，无法执行完整性校验"
  fi
}

# update_if_changed 把 bundle 内的固定交付物（deploy.sh/playbook）同步到部署目录：
# 内容不同才动作（旧版备份为 .backup.时间戳），相同或缺失时跳过。与 inventory.ini 的
# "只提示不覆盖"不同——固定交付物不携带用户修改，始终以 bundle 内最新版为准。
update_if_changed() {
  local src="$1" dst="$2"
  [[ -e "$src" ]] || return 0
  if [[ ! -e "$dst" ]]; then
    cp -a -- "$src" "$dst"
    return 0
  fi
  if ! diff -r --brief "$src" "$dst" >/dev/null 2>&1; then
    local backup="${dst}.backup.$(date +%Y%m%d-%H%M%S)"
    mv -- "$dst" "$backup"
    cp -a -- "$src" "$dst"
    log "已更新 $(basename -- "$dst")（旧版备份：$(basename -- "$backup")）"
    return 0
  fi
  return 0
}

prepare_bundle() {
  # 没有 bundle 时正常跳过；return 必须显式带 0，避免继承 [[ ]] 的失败状态触发 set -e。
  [[ -n "$BUNDLE_ARCHIVE" ]] || return 0
  verify_checksum "$BUNDLE_ARCHIVE"
  log "从整合包读取内部安装包和镜像包（约 1GB，解压约需 1-5 分钟，请耐心等待）"
  BUNDLE_EXTRACT_DIR="$(mktemp -d "$WORK_DIR/k8s-bundle-tmp.XXXXXX")"
  tar_extract "$BUNDLE_ARCHIVE" "$BUNDLE_EXTRACT_DIR"
  local packages=("$BUNDLE_EXTRACT_DIR"/k8s-offline-packages-*.tar.gz)
  local images=("$BUNDLE_EXTRACT_DIR"/k8s-accelerated-images-linux-*.tar.gz)
  ((${#packages[@]} == 1 && ${#images[@]} == 1)) || \
    die "整合包内必须有且只有一个安装包和一个镜像包（文件名需保持平铺）"
  ARCHIVE_DIR="$BUNDLE_EXTRACT_DIR"
  PACKAGE_ARCHIVE="${packages[0]}"
  IMAGE_ARCHIVE="${images[0]}"
  # bundle 内嵌固定交付物：部署脚本 + playbook（新版 bundle 一包全含）。
  # 始终同步为 bundle 内版本：内容有更新时自动替换并留备份，用户手头的脚本/ playbook
  # 不会停留在旧版（旧版曾导致 playbook_dir 路径 bug 修复不落地）。
  if [[ -f "$BUNDLE_EXTRACT_DIR/k8s-offline-deploy.sh" ]]; then
    update_if_changed "$BUNDLE_EXTRACT_DIR/k8s-offline-deploy.sh" "$WORK_DIR/k8s-offline-deploy.sh"
    chmod +x "$WORK_DIR/k8s-offline-deploy.sh" 2>/dev/null || true
  fi
  if [[ -d "$BUNDLE_EXTRACT_DIR/playbook" ]]; then
    prepare_embedded_playbook
  fi
}

# prepare_bundle_playbook_only 只从整合包里取「部署脚本 + playbook」，卸载模式专用。
#
# 为什么不用 prepare_bundle：卸载全程不碰安装包与镜像包（PACKAGE_ARCHIVE / IMAGE_ARCHIVE
# 只被 check_archives 与 extract_resources 读，卸载分支两者都不调用）。prepare_bundle 会把
# 整个 1GB 整合包解到临时目录并做一次 sha256 全量校验，纯粹是白等：多写 1GB 磁盘、多占 1GB
# 空间、多算一遍 1GB 的 sha256。
#
# 这里用 --exclude 跳过两个大包（安装包与镜像包），只解顶层的小文件。
# 不用「按成员名匹配」是因为目录成员名带不带尾斜杠在不同 tar 实现下表现不一致，
# 而 --exclude 在 GNU tar 与 bsdtar 上语义一致。
# gzip 流不可随机寻址，所以仍需把整个压缩流读完（CPU 解压，不落盘）；
# 省掉的是磁盘写入、临时空间与 sha256 那一遍。
prepare_bundle_playbook_only() {
  [[ -n "$BUNDLE_ARCHIVE" ]] || return 0
  BUNDLE_EXTRACT_DIR="$(mktemp -d "$WORK_DIR/k8s-bundle-tmp.XXXXXX")"
  log "仅从整合包读取部署脚本与 playbook（卸载不需要安装包与镜像包，跳过约 1GB 资源）"
  local err_file rc=0
  err_file="$(mktemp)"
  tar --exclude='k8s-offline-packages-*' \
      --exclude='k8s-accelerated-images-*' \
      -xzf "$BUNDLE_ARCHIVE" -C "$BUNDLE_EXTRACT_DIR" 2>"$err_file" || rc=$?
  rm -f "$err_file"
  [[ -d "$BUNDLE_EXTRACT_DIR/playbook" ]] || \
    die "整合包内没有 playbook/ 目录（tar 退出码 $rc）：这是不含卸载功能的旧版整合包，请重新上传最新整合包后再执行 --uninstall"
  if [[ -f "$BUNDLE_EXTRACT_DIR/k8s-offline-deploy.sh" ]]; then
    update_if_changed "$BUNDLE_EXTRACT_DIR/k8s-offline-deploy.sh" "$WORK_DIR/k8s-offline-deploy.sh"
    chmod +x "$WORK_DIR/k8s-offline-deploy.sh" 2>/dev/null || true
  fi
  prepare_embedded_playbook
}

# prepare_embedded_playbook 把 bundle 内 playbook/ 同步到部署目录：
# site.yml、plays/、group_vars/、ansible.cfg 有更新时自动替换（留备份）；
# inventory.ini 只在缺失时提供模板（可能含用户手改的节点 IP，绝自动覆盖）。
prepare_embedded_playbook() {
  local src="$BUNDLE_EXTRACT_DIR/playbook" item
  local copied=()
  for item in site.yml uninstall.yml plays group_vars ansible.cfg; do
    if [[ -e "$src/$item" ]]; then
      update_if_changed "$src/$item" "$WORK_DIR/$item"
      [[ -e "$WORK_DIR/$item" ]] && copied+=("$item")
    fi
  done
  # 部署目录里若残留上次 bundle 解压留下的 playbook/ 子目录，一并更新为 bundle 内版本；
  # 否则 --deploy 阶段的 check_playbook / 快速路径会用这个旧目录覆盖刚同步的新 playbook。
  if [[ -d "$WORK_DIR/playbook" ]]; then
    for item in site.yml uninstall.yml plays group_vars ansible.cfg; do
      [[ -e "$src/$item" ]] || continue
      update_if_changed "$src/$item" "$WORK_DIR/playbook/$item"
    done
  fi
  if [[ -f "$src/inventory.ini" && ! -f "$WORK_DIR/inventory.ini" ]]; then
    cp -- "$src/inventory.ini" "$WORK_DIR/inventory.ini"
    # 标记：本次运行刚同步出模板，create_inventory 不再把它当"用户已有清单"弹覆盖确认
    INVENTORY_FROM_BUNDLE=true
    # 模板里含 CHANGE_ME 标记，check_playbook 会强制用户先编辑
    if ! grep -q 'CHANGE_ME' "$WORK_DIR/inventory.ini"; then
      cat >> "$WORK_DIR/inventory.ini" <<'INVEOF'
# CHANGE_ME 替换本行上方示例 IP/主机名为实际节点信息后删除本标记
INVEOF
    fi
    copied+=("inventory.ini")
  fi
  ((${#copied[@]})) && log "已同步整合包内 playbook 到 ${WORK_DIR}：${copied[*]}"
}

check_archives() {
  local package_name image_name bundle_name host_arch image_entries apiserver_entry pause_entry
  package_name="$(basename -- "$PACKAGE_ARCHIVE")"
  image_name="$(basename -- "$IMAGE_ARCHIVE")"

  [[ "$package_name" =~ ^k8s-offline-packages-(.*)-(v[0-9]+\.[0-9]+\.[0-9]+)-linux-(amd64|arm64)\.tar\.gz$ ]] || \
    die "无法从安装包文件名解析目标系统、Kubernetes 版本和架构：$package_name"
  PACKAGE_TARGET="${BASH_REMATCH[1]}"
  K8S_VERSION="${BASH_REMATCH[2]}"
  K8S_MINOR="${K8S_VERSION#v}"
  K8S_MINOR="${K8S_MINOR%.*}"
  PACKAGE_ARCH="${BASH_REMATCH[3]}"

  [[ "$image_name" =~ ^k8s-accelerated-images-linux-(amd64|arm64)\.tar\.gz$ ]] || \
    die "无法从镜像包文件名解析架构：$image_name"
  [[ "${BASH_REMATCH[1]}" == "$PACKAGE_ARCH" ]] || die "安装包与镜像包架构不一致"

  if [[ -n "$BUNDLE_ARCHIVE" ]]; then
    bundle_name="$(basename -- "$BUNDLE_ARCHIVE")"
    [[ "$bundle_name" =~ ^k8s-offline-bundle-([0-9]+\.[0-9]+\.[0-9]+)-(.+)-(amd64|arm64)\.tar\.gz$ ]] || \
      die "无法从整合包文件名解析版本、目标系统和架构：$bundle_name"
    [[ "${BASH_REMATCH[1]}" == "${K8S_VERSION#v}" && "${BASH_REMATCH[2]}" == "$PACKAGE_TARGET" && "${BASH_REMATCH[3]}" == "$PACKAGE_ARCH" ]] || \
      die "整合包文件名与内部安装包的版本、目标系统或架构不一致"
  fi

  case "$(uname -m)" in
    x86_64|amd64) host_arch=amd64 ;;
    aarch64|arm64) host_arch=arm64 ;;
    *) die "不支持的控制机架构：$(uname -m)" ;;
  esac
  [[ "$host_arch" == "$PACKAGE_ARCH" ]] || \
    die "压缩包架构为 ${PACKAGE_ARCH}，当前控制机为 ${host_arch}，不能混用"

  image_entries="$(tar -tzf "$IMAGE_ARCHIVE")"
  apiserver_entry="$(awk '/\/registry\.k8s\.io_kube-apiserver_v[0-9]/{line=$0} END{print line}' <<<"$image_entries")"
  [[ -n "$apiserver_entry" ]] || die "镜像包中缺少 kube-apiserver，文件可能不完整"
  [[ "$apiserver_entry" == *"registry.k8s.io_kube-apiserver_${K8S_VERSION}.tar" ]] || \
    die "版本不一致：安装包是 ${K8S_VERSION}，但镜像包是 ${apiserver_entry}；请重新生成镜像包，不要混用"

  pause_entry="$(awk '/\/registry\.k8s\.io_pause_[0-9]/{line=$0} END{print line}' <<<"$image_entries")"
  [[ "$pause_entry" == *"/registry.k8s.io_pause_"*".tar" ]] || die "镜像包中缺少 pause，文件可能不完整"
  PAUSE_VERSION="${pause_entry##*/registry.k8s.io_pause_}"
  PAUSE_VERSION="${PAUSE_VERSION%.tar}"
  [[ -n "$PAUSE_VERSION" ]] || die "无法从镜像包解析 pause 版本"

  log "压缩包核对通过：Kubernetes ${K8S_VERSION}，pause ${PAUSE_VERSION}，linux/$PACKAGE_ARCH"
}

validate_resources() {
  local dir="$1"
  local path
  for path in offline-packages.yaml images-master images-node; do
    [[ -e "$dir/$path" ]] || die "解压结果缺少 $path"
  done
  [[ -f "$dir/images-master/registry.k8s.io_kube-apiserver_${K8S_VERSION}.tar" ]] || \
    die "解压后的 master 镜像版本与安装包不一致"
  [[ -f "$dir/images-node/registry.k8s.io_kube-proxy_${K8S_VERSION}.tar" ]] || \
    die "解压后的 node 镜像版本与安装包不一致"
  [[ -d "$dir/rpms" || -d "$dir/debs" ]] || die "解压结果缺少节点 rpms/ 或 debs/"
}

extract_resources() {
  local replace=false
  local backup=""

  if [[ -e "$RESOURCE_DIR" ]]; then
    if confirm_overwrite "$RESOURCE_DIR"; then
      replace=true
    else
      [[ -d "$RESOURCE_DIR" && -f "$RESOURCE_DIR/offline-packages.yaml" ]] || \
        die "已保留 ${RESOURCE_DIR}，但它不是有效资源目录"
      grep -Fqx "kubernetes_version: $K8S_VERSION" "$RESOURCE_DIR/offline-packages.yaml" || \
        die "已保留旧资源，但其版本与本次压缩包不一致；请重新执行并选择 y 覆盖"
      grep -Fqx "target: $PACKAGE_TARGET" "$RESOURCE_DIR/offline-packages.yaml" || \
        die "已保留旧资源，但其目标系统与本次压缩包（$PACKAGE_TARGET）不一致；请重新执行并选择 y 覆盖"
      grep -Fqx "arch: $PACKAGE_ARCH" "$RESOURCE_DIR/offline-packages.yaml" || \
        die "已保留旧资源，但其架构与本次压缩包（$PACKAGE_ARCH）不一致；请重新执行并选择 y 覆盖"
      validate_resources "$RESOURCE_DIR"
      log "已保留现有资源目录：$RESOURCE_DIR"
      return
    fi
  fi

  log "解压两类离线资源到 ${RESOURCE_DIR}（大包解压约需 1-5 分钟，请耐心等待）"
  STAGING_DIR="$(mktemp -d "$WORK_DIR/k8s-pkgs-tmp.XXXXXX")"
  log "正在解压系统安装包（$(basename -- "$PACKAGE_ARCHIVE")）..."
  tar_extract "$PACKAGE_ARCHIVE" "$STAGING_DIR"
  log "正在解压镜像包（$(basename -- "$IMAGE_ARCHIVE")）..."
  tar_extract "$IMAGE_ARCHIVE" "$STAGING_DIR"
  validate_resources "$STAGING_DIR"

  if [[ "$replace" == true ]]; then
    backup="${RESOURCE_DIR}.backup.$(date +%Y%m%d-%H%M%S).$$"
    mv -- "$RESOURCE_DIR" "$backup"
    if mv -- "$STAGING_DIR" "$RESOURCE_DIR"; then
      STAGING_DIR=""
      log "新资源已生效；原目录已备份到 $backup"
    else
      mv -- "$backup" "$RESOURCE_DIR" || warn "恢复原目录失败，旧目录仍保留在 $backup"
      die "替换资源目录失败，已尝试恢复原目录"
    fi
  else
    mv -- "$STAGING_DIR" "$RESOURCE_DIR"
    STAGING_DIR=""
  fi
}

as_root() {
  if ((EUID == 0)); then
    "$@"
  else
    command -v sudo >/dev/null 2>&1 || die "安装 Ansible 需要 root 权限，且当前系统没有 sudo"
    sudo "$@"
  fi
}

# playbook 要求 ansible-core >= 2.12（loop/loop_control.label 等语法）。
ANSIBLE_MIN_MAJOR=2
ANSIBLE_MIN_MINOR=12
# venv 安装位置（延迟求值：WORK_DIR 由 locate_archives 在主流程赋值）；
# ensure_ansible_command 统一把后续调用指向可用实例。
ANSIBLE_VENV=""
ansible_venv_path() {
  # 只给变量赋值不打印：输出会混进脚本正常日志
  [[ -n "$ANSIBLE_VENV" ]] || ANSIBLE_VENV="$WORK_DIR/k8s-ansible-venv"
}
ANSIBLE_BIN=""

# ansible_version_ok 判断 ansible 版本是否满足 playbook 最低要求。
# 参数：可选的 ansible 命令路径（缺省取 PATH 中的 ansible）。
ansible_version_ok() {
  local ansible_cmd="${1:-ansible}"
  local version
  version=$("$ansible_cmd" --version 2>/dev/null | awk 'NR==1{gsub(/[^0-9.]/, ""); print}') || return 1
  [[ -n "$version" ]] || return 1
  local major minor
  IFS=. read -r major minor _ <<<"$version"
  ((major > ANSIBLE_MIN_MAJOR)) && return 0
  ((major == ANSIBLE_MIN_MAJOR && minor >= ANSIBLE_MIN_MINOR))
}

# ensure_ansible_command 确定 ANSIBLE_BIN：优先系统实例，其次既有 venv，最后离线安装。
ensure_ansible_command() {
  ansible_venv_path

  if command -v ansible >/dev/null 2>&1 && command -v ansible-playbook >/dev/null 2>&1; then
    if ansible_version_ok; then
      ANSIBLE_BIN=""
      log "使用系统已安装的 Ansible：$(ansible --version | awk 'NR==1{print}')"
      return
    fi
    log "系统 Ansible 版本过低（要求 >= $ANSIBLE_MIN_MAJOR.${ANSIBLE_MIN_MINOR}），改用安装包内 wheel 离线安装到虚拟环境"
  elif [[ -x "$ANSIBLE_VENV/bin/ansible" && -x "$ANSIBLE_VENV/bin/ansible-playbook" ]]; then
    if ansible_version_ok "$ANSIBLE_VENV/bin/ansible"; then
      ANSIBLE_BIN="$ANSIBLE_VENV/bin/"
      log "复用已存在的 Ansible 虚拟环境：$ANSIBLE_VENV"
      return
    fi
  fi

  local wheel_dir="$RESOURCE_DIR/ansible-pip-pkgs"
  [[ -d "$wheel_dir" ]] || die "未安装可用 Ansible，且安装包中缺少 ${wheel_dir}（wheel 离线包）"
  command -v python3 >/dev/null 2>&1 || die "离线安装 Ansible 需要 python3，请先安装"
  python3 -m venv --help >/dev/null 2>&1 || die "python3 缺少 venv 模块（RHEL 需 python3-devel 所在组件或系统提供 python3-venv 能力）"

  log "在虚拟环境中离线安装 Ansible（不污染系统 Python）"
  # venv 创建用 --without-pip：不依赖 ensurepip——Ubuntu/Debian 控制机默认未装
  # python3-venv，直接 python3 -m venv 必失败（实测：--help 检查通过、创建时才炸），
  # 离线环境又无法补装 python3-venv。pip 改用安装包内的 pip wheel 引导，
  # RedHat 与 Debian 控制机走同一条路径。
  if [[ ! -d "$ANSIBLE_VENV" ]]; then
    python3 -m venv --without-pip "$ANSIBLE_VENV" || die "创建虚拟环境失败：$ANSIBLE_VENV"
  fi
  # venv 内无 pip 时用 wheel 引导（pip 官方支持的 zipapp 执行方式：python pip.whl/pip）
  if ! "$ANSIBLE_VENV/bin/python" -m pip --version >/dev/null 2>&1; then
    local pip_whl
    pip_whl="$(find "$wheel_dir" -maxdepth 1 -name 'pip-*-py3-none-any.whl' | head -1)"
    [[ -n "$pip_whl" ]] || die "${wheel_dir} 缺少 pip wheel（旧版收集包？），请用新版收集工具重新生成"
    if ! "$ANSIBLE_VENV/bin/python" "$pip_whl/pip" install --no-index --find-links="$wheel_dir" pip \
        > "$ANSIBLE_VENV/pip-bootstrap.log" 2>&1; then
      tail -20 "$ANSIBLE_VENV/pip-bootstrap.log" >&2 || true
      die "venv 内引导 pip 失败（完整日志：$ANSIBLE_VENV/pip-bootstrap.log）"
    fi
  fi
  # 输出重定向到日志文件：pip 升级提示等噪音不刷屏，失败时才展示细节
  if ! "$ANSIBLE_VENV/bin/pip" install --no-index --find-links="$wheel_dir" ansible \
      > "$ANSIBLE_VENV/pip-install.log" 2>&1; then
    tail -20 "$ANSIBLE_VENV/pip-install.log" >&2 || true
    die "venv 内 pip 离线安装失败，请确认 $wheel_dir 内 wheel 与本机 Python 版本匹配（完整日志：$ANSIBLE_VENV/pip-install.log）"
  fi
  [[ -x "$ANSIBLE_VENV/bin/ansible" && -x "$ANSIBLE_VENV/bin/ansible-playbook" ]] || \
    die "venv 安装结束后仍找不到 ansible/ansible-playbook"
  ANSIBLE_BIN="$ANSIBLE_VENV/bin/"
  log "Ansible 离线安装完成：$("$ANSIBLE_VENV/bin/ansible" --version 2>/dev/null | awk 'NR==1{print}')"
}

# run_ansible 统一入口：优先 venv，其次系统 PATH。
run_ansible() {
  if [[ -n "$ANSIBLE_BIN" ]]; then
    "$ANSIBLE_BIN$1" "${@:2}"
  else
    "$@"
  fi
}

# check_remote_privileges 在修改任何节点前验证所有主机都能取得 root 权限。
# 普通用户 SSH 并不等于可部署：sudoers 缺失、sudo 要密码或 requiretty 都要在这里明确暴露，
# 避免跑到容器运行时/kubeadm 阶段才留下半配置节点。root 直连同样适用（become 到 root 幂等）。
check_remote_privileges() {
  log "检查所有节点的 root/sudo 提权能力"
  local out="" rc=0
  if [[ "$ASK_BECOME_PASS" == true ]]; then
    # 不能放进命令替换：否则会吞掉 BECOME password 提示，用户看不到该输入什么。
    run_ansible ansible all -i inventory.ini -b -m shell \
      -a 'test "$(id -u)" -eq 0' -o "${ANSIBLE_BECOME_ARGS[@]}" || rc=$?
  else
    out="$(run_ansible ansible all -i inventory.ini -b -m shell \
      -a 'test "$(id -u)" -eq 0' -o 2>&1)" || rc=$?
  fi
  if ((rc == 0)); then
    log "所有节点均已能通过 root 或 sudo 提权"
    return
  fi

  printf '%s\n' "$out" >&2
  if [[ "$ASK_BECOME_PASS" == true ]]; then
    die "节点 sudo 提权失败。请确认 ansible_user 正确、该账号在 sudoers 中有权限、密码正确；若 sudoers 配置了 requiretty 或限定命令，也需允许 Ansible 提权"
  fi
  if grep -Eqi 'Missing sudo password|a password is required|password is required|sudo:.*password|没有密码|需要密码' <<<"$out"; then
    die "节点 sudo 需要密码。请重新执行：bash $(basename -- "${BASH_SOURCE[0]}") $([[ "$UNINSTALL" == true ]] && printf '%s' '--uninstall' || printf '%s' '--deploy') --ask-become-pass；或为部署账号配置 NOPASSWD sudo"
  fi
  die "节点提权失败。生产环境请在 inventory.ini 的 [k8s_cluster:vars] 中设置普通 SSH 用户 ansible_user，并确保该用户可通过 sudo 获得 root 权限；也可以继续使用 root 密钥直连。请根据上方 Ansible 输出修正 sudoers/账号配置"
}

install_ansible() {
  ansible_venv_path

  ensure_ansible_command
}

create_inventory() {
  local inventory="$WORK_DIR/inventory.ini"
  local backup=""
  if [[ -e "$inventory" ]]; then
    [[ -f "$inventory" ]] || die "$inventory 已存在且不是普通文件，请先处理"
    # 本次运行刚从整合包同步出模板：不是用户手改的清单，直接使用，不再弹覆盖确认
    if [[ "$INVENTORY_FROM_BUNDLE" == true ]]; then
      log "使用整合包内的机器清单模板：${inventory}（本次刚同步，跳过覆盖确认）"
      return
    fi
    if ! confirm_overwrite "$inventory"; then
      log "保留现有机器清单：$inventory"
      return
    fi
    backup="${inventory}.backup.$(date +%Y%m%d-%H%M%S).$$"
    cp -p -- "$inventory" "$backup"
    log "原机器清单已备份到 $backup"
  fi
  cat >"$inventory" <<'EOF'
# CHANGE_ME：部署前必须替换下面的示例 IP，并按实际节点增删行。
# 主机名不可重复；kubeadm 要求主机名、MAC 和 product_uuid 唯一。

[k8s_master]
k8s-master01 ansible_host=192.168.10.10

[k8s_nodes]
k8s-node01 ansible_host=192.168.10.11
k8s-node02 ansible_host=192.168.10.12

[k8s_cluster:children]
k8s_master
k8s_nodes

# 生产推荐：普通用户密钥 SSH + sudo，不需要开放 root 远程登录。
# 默认使用控制机当前用户名连接；节点用户名不同或需指定密钥时，取消注释并修改：
# [k8s_cluster:vars]
# ansible_user=ops
# ansible_become_method=sudo
# ansible_become_user=root
# ansible_ssh_private_key_file=~/.ssh/id_ed25519
#
# NOPASSWD sudo：bash k8s-offline-deploy.sh --deploy
# 密码 sudo：   bash k8s-offline-deploy.sh --deploy --ask-become-pass
# 不要把 sudo 密码明文写入 inventory.ini。
EOF
  log "已生成机器清单模板：$WORK_DIR/inventory.ini"
}

check_playbook() {
  local path
  # 用户手工解压 bundle 时 playbook/ 以子目录形式存在：同步到部署目录（有更新自动替换）
  # 卸载模式跳过这一步：卸载走的是完整流程，prepare_embedded_playbook 已把整合包内最新
  # playbook 同步到部署目录**和** playbook/ 子目录；若子目录是上一版 bundle 留下的旧文件，
  # 这里再反向同步会把刚同步好的 plays/（含 99-uninstall.yml）覆盖回旧版，导致卸载漏项。
  if [[ -d "$WORK_DIR/playbook" && "$UNINSTALL" != true ]]; then
    for path in site.yml uninstall.yml plays group_vars ansible.cfg; do
      update_if_changed "$WORK_DIR/playbook/$path" "$WORK_DIR/$path"
    done
    log "已把 playbook/ 内容同步到部署目录"
  fi
  for path in site.yml group_vars/all.yml plays; do
    [[ -e "$WORK_DIR/$path" ]] || \
      die "缺少 ${WORK_DIR}/${path}。请先把配套 Ansible playbook 文件放到部署目录；离线压缩包不包含 playbook 本体"
  done
  # 旧版 playbook 自愈：没有 deploy_root 变量说明 playbook 早于路径修复版，
  # 资源路径会解析到 plays/k8s-pkgs（差一层）必然失败——直接打补丁修好，
  # 不让用户手动改文件。
  if ! grep -q 'deploy_root' "$WORK_DIR/group_vars/all.yml"; then
    log "检测到旧版 playbook（缺少 deploy_root 路径变量），正在自动修复……"
    # 备份后再改（失败可回滚）
    local pb_backup="$WORK_DIR/playbook-patch.backup.$(date +%Y%m%d-%H%M%S)"
    mkdir -p "$pb_backup"
    cp -a -- "$WORK_DIR/group_vars" "$WORK_DIR/plays" "$pb_backup/" 2>/dev/null || true
    # 1. play 文件：{{ playbook_dir }}/k8s-pkgs/ → {{ deploy_root }}/k8s-pkgs/
    sed -i 's|{{ playbook_dir }}/k8s-pkgs/|{{ deploy_root }}/k8s-pkgs/|g' "$WORK_DIR"/plays/*.yml
    # 2. group_vars 追加 deploy_root 定义（幂等：已存在则不追加）
    if ! grep -q '^deploy_root:' "$WORK_DIR/group_vars/all.yml"; then
      cat >> "$WORK_DIR/group_vars/all.yml" <<'PAEOF'

# 部署根目录（playbook 放哪都行，自动推导，不依赖绝对路径）
deploy_root: "{{ (playbook_dir ~ '/..') | normpath }}"
PAEOF
    fi
    # 验证补丁生效
    if grep -q '^deploy_root:' "$WORK_DIR/group_vars/all.yml" && \
       grep -rq 'deploy_root' "$WORK_DIR/plays/"; then
      log "旧版 playbook 已自动修复完成（原文件备份：$(basename -- "$pb_backup")）"
    else
      die "playbook 自动修复失败，请手动更新 plays/*.yml 和 group_vars/all.yml（备份在 ${pb_backup}）"
    fi
  fi
  # 只检查非注释行：模板说明注释本身含 CHANGE_ME 字样，不能误伤已编辑的清单
  if grep -v '^[[:space:]]*#' "$WORK_DIR/inventory.ini" | grep -q 'CHANGE_ME'; then
    die "请先编辑 $WORK_DIR/inventory.ini，替换示例 IP/主机名并删除 CHANGE_ME 标记，然后重新执行 --deploy"
  fi
}

check_group_vars() {
  # 使用 Ansible 自带的 Python 3 标准库，只读取顶层标量，不改写用户 YAML 或注释。
  python3 - "$RESOURCE_DIR/offline-packages.yaml" "$WORK_DIR/group_vars/all.yml" "$PAUSE_VERSION" <<'PY'
import sys


def read_top_level(path):
    values = {}
    with open(path, encoding="utf-8") as f:
        for raw in f:
            if not raw.strip() or raw.lstrip().startswith("#") or raw[0].isspace():
                continue
            key, separator, value = raw.partition(":")
            if not separator:
                continue
            value = value.split("#", 1)[0].strip().strip(" \"'")
            values[key.strip()] = value
    return values


plan_path, config_path = sys.argv[1:3]
pause_version = sys.argv[3]
plan = read_top_level(plan_path)
config = read_top_level(config_path)
version = plan["kubernetes_version"]
minor = ".".join(version.lstrip("v").split(".")[:2])
expected = {
    "k8s_version": version,
    "k8s_minor": minor,
    "pause_version": pause_version,
    "containerd_version": plan["containerd_version"],
    "runc_version": plan["runc_version"],
    "cni_plugins_version": plan["cni_plugins_version"],
    "nerdctl_version": plan["nerdctl_version"],
}
errors = []
if config.get("offline_mode", "").lower() != "true":
    errors.append("offline_mode 必须为 true")
for key, wanted in expected.items():
    actual = config.get(key)
    if actual != wanted:
        errors.append(f"{key} 应为 {wanted}，当前为 {actual!r}")
for key in ("kube_proxy_mode", "kubeadm_config_api_version"):
    value = config.get(key, "")
    if "{{" not in value and value != plan[key]:
        errors.append(f"{key} 应为 {plan[key]}，当前为 {value!r}")
if errors:
    print("group_vars/all.yml 与离线包不一致：", file=sys.stderr)
    for item in errors:
        print("  - " + item, file=sys.stderr)
    sys.exit(1)
print(">>> group_vars/all.yml 离线开关、组件版本和代理模式核对通过")
PY
}

print_next_steps() {
  cat <<EOF

${BOLD}═══════════════════════════════════════════════════════════════════${RESET}
  第一步【准备】已完成，本次脚本做了这些事：
    ✔ SHA256 校验通过
    ✔ 整合包已解压（内部安装包 + 镜像包 + playbook 已就位）
    ✔ 离线资源已解压到 k8s-pkgs/（Kubernetes ${K8S_VERSION}）
    ✔ Ansible 已离线安装到 k8s-ansible-venv/
    ✔ 机器清单模板已生成
${BOLD}═══════════════════════════════════════════════════════════════════${RESET}
  接下来你需要手动做两件事：

  【1】编辑机器清单（把示例 IP 换成你真实节点的 IP）：
      vim $WORK_DIR/inventory.ini
      按实际节点数增删行。生产环境用普通用户 SSH 时，同时设置
      [k8s_cluster:vars] 的 ansible_user；无需开放 root 远程登录。

  【2】正式部署（改完 IP/SSH 用户后执行）：
      bash $(basename -- "${BASH_SOURCE[0]}") --deploy
      若节点 sudo 需要密码： bash $(basename -- "${BASH_SOURCE[0]}") --deploy -K
      会先检查 SSH、root/sudo 提权和 playbook 语法，通过后开始安装。

  部署完成后在 master 节点执行（普通用户用 sudo，root 可省略 sudo）：
      sudo kubectl --kubeconfig /etc/kubernetes/admin.conf get nodes -o wide
      sudo kubectl --kubeconfig /etc/kubernetes/admin.conf get pods -A
${BOLD}═══════════════════════════════════════════════════════════════════${RESET}
EOF
}

# 快速路径：重跑（无论无参还是 --deploy）且资源/清单都已就绪时跳过解包校验。
# 已完成并就位的内容：k8s-pkgs/ 资源目录、inventory.ini、playbook、Ansible venv。
# 首次运行（无 k8s-pkgs）或资源版本不一致时仍走完整准备流程。
# 每步单独跳过的兜底：venv 缺失时快速路径内 install_ansible 会补装；
# inventory.ini 缺失则回退完整流程由 create_inventory 重新生成模板。
resume_deploy_fast_path() {
  # WORK_DIR 尚未由 locate_archives 赋值：按脚本目录/当前目录推导（与 locate_archives 候选一致）
  local candidate
  for candidate in "$SCRIPT_DIR" "$PWD"; do
    if [[ -d "$candidate/k8s-pkgs" ]]; then
      WORK_DIR="$(cd -- "$candidate" && pwd -P)"
      break
    fi
  done
  local pkgs_dir="$WORK_DIR/k8s-pkgs"
  [[ -f "$pkgs_dir/offline-packages.yaml" ]] || return 1
  # 资源版本与本次压缩包一致才能复用：从 bundle/单包文件名提取版本比对。
  # 注意两种文件名版本格式不同：bundle 无 v 前缀（1.38.0），单包带 v 前缀（v1.38.0），
  # yaml 里统一为 v 前缀，提取后归一化再比对。
  local archive_name
  archive_name="$(basename -- "$(ls -1 "$WORK_DIR"/k8s-offline-bundle-*.tar.gz "$WORK_DIR"/k8s-offline-packages-*.tar.gz 2>/dev/null | head -1)")"
  [[ "$archive_name" =~ v?([0-9]+\.[0-9]+\.[0-9]+) ]] || return 1
  local bundle_ver="v${BASH_REMATCH[1]}"
  grep -Fqx "kubernetes_version: $bundle_ver" "$pkgs_dir/offline-packages.yaml" || return 1
  # 目标系统与架构也必须一致：同版本换系统（rocky→ubuntu）或换架构时，
  # 只核对版本会静默复用旧资源（rpms 当 debs 用），必须回退完整流程重新核对。
  local res_target res_arch
  res_target="$(awk -F': ' '/^target:/{print $2; exit}' "$pkgs_dir/offline-packages.yaml")"
  res_arch="$(awk -F': ' '/^arch:/{print $2; exit}' "$pkgs_dir/offline-packages.yaml")"
  if [[ "$archive_name" =~ ^k8s-offline-bundle-[0-9]+\.[0-9]+\.[0-9]+-(.+)-(amd64|arm64)\.tar\.gz$ ]]; then
    [[ "${BASH_REMATCH[1]}" == "$res_target" && "${BASH_REMATCH[2]}" == "$res_arch" ]] || return 1
  elif [[ "$archive_name" =~ ^k8s-offline-packages-(.+)-v[0-9]+\.[0-9]+\.[0-9]+-linux-(amd64|arm64)\.tar\.gz$ ]]; then
    [[ "${BASH_REMATCH[1]}" == "$res_target" && "${BASH_REMATCH[2]}" == "$res_arch" ]] || return 1
  fi
  [[ -f "$WORK_DIR/inventory.ini" ]] || return 1
  # playbook 允许以 bundle 解压出的子目录形式存在（快速路径内就地同步更新）
  local item
  if [[ -d "$WORK_DIR/playbook" ]]; then
    for item in site.yml uninstall.yml plays group_vars ansible.cfg; do
      update_if_changed "$WORK_DIR/playbook/$item" "$WORK_DIR/$item"
    done
    log "已把 playbook/ 内容同步到部署目录"
  fi
  [[ -f "$WORK_DIR/site.yml" && -d "$WORK_DIR/plays" && -f "$WORK_DIR/group_vars/all.yml" ]] || return 1
  if [[ "$DEPLOY" == true ]]; then
    log "检测到资源与配置已就绪（${bundle_ver}），跳过解包直接进入部署检查"
  else
    log "检测到资源与配置已就绪（${bundle_ver}），跳过已完成的步骤：解压整合包、解压安装包/镜像包、Ansible 安装、清单模板"
    log "如需强制重新解压：删除 $pkgs_dir 目录后重跑本脚本"
  fi
  return 0
}

# 卸载不需要校正控制机时钟（ensure_clock 可能弹交互确认，且会改动本机时间），
# 也不需要校正节点时钟（check_node_clocks 只在 --deploy 分支调用）。
if [[ "$UNINSTALL" != true ]]; then
  ensure_clock
fi

if [[ "$UNINSTALL" == true ]]; then
  # ---------- 卸载专用准备流程 ----------
  # 卸载只需要三样东西：含 uninstall.yml 的最新 playbook、可用的 Ansible、现有的 inventory.ini。
  #
  # 与 --deploy 的准备流程相比，卸载刻意**跳过**四步：
  #   1. extract_resources —— 卸载不碰资源包，跳过它就不会弹「是否覆盖 k8s-pkgs」的交互确认；
  #   2. create_inventory  —— 现有 inventory.ini 是用户手改的节点列表，不能被模板覆盖，也不该弹确认；
  #   3. verify_checksum / check_archives —— 校验的是资源包内容，与卸载无关（整合包自身也不校验：
  #      playbook 解不出来时下面的 die 会直接报错，不需要先花一遍 1GB 的 sha256）；
  #   4. ensure_clock / check_node_clocks —— 卸载不校正任何时钟。
  # 结论：卸载全程没有任何交互确认，不会改动控制机时间，不会覆盖 inventory.ini 与 k8s-pkgs。
  #
  # 一律从新上传的整合包同步 playbook，不走快速路径：
  #   快速路径只同步部署目录里已存在的 playbook/ 子目录，不会从新上传的整合包取 playbook，
  #   用旧 playbook 卸载会漏项；确定性比省下的几分钟解压时间重要。
  # 但只解顶层两项（部署脚本 + playbook/），不解 1GB 的安装包与镜像包：
  #   卸载全程不读 PACKAGE_ARCHIVE / IMAGE_ARCHIVE（check_archives、extract_resources
  #   都只在 --deploy 分支调用），整包解压是白等。
  log "卸载模式：从整合包同步最新 playbook（含 uninstall.yml）"
  locate_archives
  prepare_bundle_playbook_only
  # RESOURCE_DIR 只给 install_ansible 兜底用（venv 缺失时才需要离线 wheel 包）；
  # 部署时建好的虚拟环境存在时，install_ansible 直接复用，不会读这里。
  RESOURCE_DIR="$WORK_DIR/k8s-pkgs"
  install_ansible
elif resume_deploy_fast_path; then
  RESOURCE_DIR="$WORK_DIR/k8s-pkgs"
  K8S_VERSION="$(awk -F': ' '/^kubernetes_version:/{print $2; exit}' "$RESOURCE_DIR/offline-packages.yaml")"
  PACKAGE_TARGET="$(awk -F': ' '/^target:/{print $2; exit}' "$RESOURCE_DIR/offline-packages.yaml")"
  K8S_MINOR="${K8S_VERSION#v}"
  K8S_MINOR="${K8S_MINOR%.*}"
  # pause 精确版本从已解压的镜像文件名提取（yaml 无该字段，与 check_archives 同法）
  pause_entry="$(ls "$RESOURCE_DIR/images-master/registry.k8s.io_pause_"*.tar 2>/dev/null | head -1)"
  [[ -n "$pause_entry" ]] || die "快速路径失败：$RESOURCE_DIR/images-master 中未找到 pause 镜像"
  PAUSE_VERSION="${pause_entry##*/registry.k8s.io_pause_}"
  PAUSE_VERSION="${PAUSE_VERSION%.tar}"
  # venv 已就位时只做复用检测（设置 ANSIBLE_BIN），秒级完成；缺失时按完整流程安装
  install_ansible
else
  locate_archives
  prepare_bundle
  verify_checksum "$PACKAGE_ARCHIVE"
  verify_checksum "$IMAGE_ARCHIVE"
  check_archives
  extract_resources
  install_ansible
  create_inventory
fi

if [[ "$DEPLOY" != true && "$UNINSTALL" != true ]]; then
  print_next_steps
  exit 0
fi

check_playbook

# ---------- 完全卸载分支 ----------
# 不做 check_group_vars（版本核对与卸载无关，且版本不一致时不该拦住清理），
# 不做 check_node_clocks（卸载不需要校正节点时间）。
if [[ "$UNINSTALL" == true ]]; then
  [[ -f "$WORK_DIR/uninstall.yml" ]] || \
    die "缺少 ${WORK_DIR}/uninstall.yml。部署目录里没有卸载 playbook：请确认上传的是含卸载功能的整合包，并与本脚本放在同一目录后重新执行 --uninstall"
  [[ -f "$WORK_DIR/inventory.ini" ]] || \
    die "缺少 ${WORK_DIR}/inventory.ini。卸载需要用它定位节点；请把部署时用的 inventory.ini 放回部署目录（不要用模板，模板里的 IP 是示例值）"
  cd -- "$WORK_DIR"
  log "检查控制机到所有节点的 SSH/Ansible 连通性"
  run_ansible ansible all -i inventory.ini -m ping -e ansible_become=false
  check_remote_privileges
  log "检查卸载 playbook 语法"
  run_ansible ansible-playbook -i inventory.ini uninstall.yml --syntax-check
  warn "即将完全卸载：移除 k8s 三件套、containerd、runc、nerdctl、buildkit、CNI 插件及其全部数据目录"
  warn "并还原 /etc/hosts、/etc/fstab 的 swap 行、SELinux 配置、内核模块与 sysctl 配置、/root/.kube、/root/.bashrc 里的 kubectl 补全块"
  warn "该操作不可逆。主机名与系统时间无法撤销；SELinux 配置写回后需重启节点才彻底生效"
  log "开始执行完全卸载"
  run_ansible ansible-playbook -i inventory.ini uninstall.yml "${ANSIBLE_BECOME_ARGS[@]}"
  log "卸载 playbook 执行完成。请查看上方各节点的「卸载后现状」与「残留检查」结论；PLAY RECAP 中 failed 的节点表示仍有残留项未清干净"
  exit 0
fi

check_group_vars
cd -- "$WORK_DIR"
log "检查控制机到所有节点的 SSH/Ansible 连通性"
run_ansible ansible all -i inventory.ini -m ping -e ansible_become=false
check_remote_privileges
check_node_clocks
log "检查 playbook 语法"
run_ansible ansible-playbook -i inventory.ini site.yml --syntax-check
log "开始执行 Kubernetes 完全离线部署"
run_ansible ansible-playbook -i inventory.ini site.yml "${ANSIBLE_BECOME_ARGS[@]}"
log "Ansible playbook 执行完成。请在 master 上执行 kubectl --kubeconfig /etc/kubernetes/admin.conf get nodes -o wide 和 kubectl --kubeconfig /etc/kubernetes/admin.conf get pods -A 检查集群（普通 sudo 用户在命令前加 sudo）"
