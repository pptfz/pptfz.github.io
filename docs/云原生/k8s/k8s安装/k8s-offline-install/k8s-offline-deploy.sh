#!/usr/bin/env bash
# Kubernetes 完全离线部署入口：准备资源、安装 Ansible、检查配置并执行 playbook。
set -Eeuo pipefail
shopt -s nullglob

DEPLOY=false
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

log() { printf '\n>>> %s\n' "$*"; }
warn() { printf '\n警告：%s\n' "$*" >&2; }
die() { printf '\n错误：%s\n' "$*" >&2; exit 1; }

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

usage() {
  cat <<'EOF'
用法：
  bash k8s-offline-deploy.sh           准备资源、离线安装 Ansible、生成机器清单模板
  bash k8s-offline-deploy.sh --deploy  检查配置并执行 Ansible 部署
  bash k8s-offline-deploy.sh -h        显示本帮助

典型流程：
  1. 上传三个文件到服务器同一目录：整合包 k8s-offline-bundle-*.tar.gz、
     对应 .sha256、本脚本（单包部署则上传安装包+镜像包两个 tar.gz 及 .sha256）
  2. 第一次执行：bash k8s-offline-deploy.sh
     校验 SHA256 → 解压整合包（约 1-5 分钟）→ 离线安装 Ansible 到虚拟环境
     k8s-ansible-venv/ → 生成 inventory.ini 模板
  3. 编辑 inventory.ini：替换示例 IP 为实际节点 IP（10.x/192.168.x），
     按实际节点增删行；root 免密 SSH 需提前打通
  4. 核对 group_vars/all.yml：offline_mode: true 及组件版本
  5. 正式部署：bash k8s-offline-deploy.sh --deploy
     SSH 连通性检查 → playbook 语法检查 → 执行 ansible-playbook
  6. 部署完成后在 master 节点执行 kubectl get nodes -o wide 验证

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
    -h|--help) usage; exit 0 ;;
    *) usage >&2; die "不支持参数：$1" ;;
  esac
  shift
done

# 在同一候选目录中配对安装包和镜像包，避免从不同版本目录各取一个。
try_archive_dir() {
  local dir="$1"
  local packages=("$dir"/k8s-offline-packages-*.tar.gz)
  local images=("$dir"/k8s-accelerated-images-linux-*.tar.gz)
  local bundles=("$dir"/k8s-offline-bundle-*.tar.gz)

  PACKAGE_ARCHIVE=""
  IMAGE_ARCHIVE=""
  BUNDLE_ARCHIVE=""
  if ((${#packages[@]} == 1 && ${#images[@]} == 1)); then
    PACKAGE_ARCHIVE="${packages[0]}"
    IMAGE_ARCHIVE="${images[0]}"
  elif ((${#bundles[@]} == 1)); then
    BUNDLE_ARCHIVE="${bundles[0]}"
  elif ((${#bundles[@]} > 1)); then
    die "$dir 中有多个整合包，请只保留本次要安装的版本"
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
  tar -xzf "$BUNDLE_ARCHIVE" -C "$BUNDLE_EXTRACT_DIR"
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

# prepare_embedded_playbook 把 bundle 内 playbook/ 同步到部署目录：
# site.yml、plays/、group_vars/、ansible.cfg 有更新时自动替换（留备份）；
# inventory.ini 只在缺失时提供模板（可能含用户手改的节点 IP，绝自动覆盖）。
prepare_embedded_playbook() {
  local src="$BUNDLE_EXTRACT_DIR/playbook" item
  local copied=()
  for item in site.yml plays group_vars ansible.cfg; do
    if [[ -e "$src/$item" ]]; then
      update_if_changed "$src/$item" "$WORK_DIR/$item"
      [[ -e "$WORK_DIR/$item" ]] && copied+=("$item")
    fi
  done
  if [[ -f "$src/inventory.ini" && ! -f "$WORK_DIR/inventory.ini" ]]; then
    cp -- "$src/inventory.ini" "$WORK_DIR/inventory.ini"
    # 模板里含 CHANGE_ME 标记，check_playbook 会强制用户先编辑
    if ! grep -q 'CHANGE_ME' "$WORK_DIR/inventory.ini"; then
      cat >> "$WORK_DIR/inventory.ini" <<'INVEOF'
# CHANGE_ME 替换本行上方示例 IP/主机名为实际节点信息后删除本标记
INVEOF
    fi
    copied+=("inventory.ini")
  fi
  ((${#copied[@]})) && log "已同步整合包内 playbook 到 $WORK_DIR：${copied[*]}"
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
        die "已保留 $RESOURCE_DIR，但它不是有效资源目录"
      grep -Fqx "kubernetes_version: $K8S_VERSION" "$RESOURCE_DIR/offline-packages.yaml" || \
        die "已保留旧资源，但其版本与本次压缩包不一致；请重新执行并选择 y 覆盖"
      validate_resources "$RESOURCE_DIR"
      log "已保留现有资源目录：$RESOURCE_DIR"
      return
    fi
  fi

  log "解压两类离线资源到 $RESOURCE_DIR（大包解压约需 1-5 分钟，请耐心等待）"
  STAGING_DIR="$(mktemp -d "$WORK_DIR/k8s-pkgs-tmp.XXXXXX")"
  log "正在解压系统安装包（$(basename -- "$PACKAGE_ARCHIVE")）..."
  tar -xzf "$PACKAGE_ARCHIVE" -C "$STAGING_DIR"
  log "正在解压镜像包（$(basename -- "$IMAGE_ARCHIVE")）..."
  tar -xzf "$IMAGE_ARCHIVE" -C "$STAGING_DIR"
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
    log "系统 Ansible 版本过低（要求 >= $ANSIBLE_MIN_MAJOR.$ANSIBLE_MIN_MINOR），改用安装包内 wheel 离线安装到虚拟环境"
  elif [[ -x "$ANSIBLE_VENV/bin/ansible" && -x "$ANSIBLE_VENV/bin/ansible-playbook" ]]; then
    if ansible_version_ok "$ANSIBLE_VENV/bin/ansible"; then
      ANSIBLE_BIN="$ANSIBLE_VENV/bin/"
      log "复用已存在的 Ansible 虚拟环境：$ANSIBLE_VENV"
      return
    fi
  fi

  local wheel_dir="$RESOURCE_DIR/ansible-pip-pkgs"
  [[ -d "$wheel_dir" ]] || die "未安装可用 Ansible，且安装包中缺少 $wheel_dir（wheel 离线包）"
  command -v python3 >/dev/null 2>&1 || die "离线安装 Ansible 需要 python3，请先安装"
  python3 -m venv --help >/dev/null 2>&1 || die "python3 缺少 venv 模块（RHEL 需 python3-devel 所在组件或系统提供 python3-venv 能力）"

  log "在虚拟环境中离线安装 Ansible（不污染系统 Python）"
  [[ -d "$ANSIBLE_VENV" ]] || python3 -m venv "$ANSIBLE_VENV" || die "创建虚拟环境失败：$ANSIBLE_VENV"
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

install_ansible() {
  ansible_venv_path

  ensure_ansible_command
}

create_inventory() {
  local inventory="$WORK_DIR/inventory.ini"
  local backup=""
  if [[ -e "$inventory" ]]; then
    [[ -f "$inventory" ]] || die "$inventory 已存在且不是普通文件，请先处理"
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

# 非 root SSH 用户或自定义密钥时，取消注释并修改：
# [k8s_cluster:vars]
# ansible_user=root
# ansible_ssh_private_key_file=~/.ssh/id_rsa
EOF
  log "已生成机器清单模板：$WORK_DIR/inventory.ini"
}

check_playbook() {
  local path
  # 用户手工解压 bundle 时 playbook/ 以子目录形式存在：同步到部署目录（有更新自动替换）
  if [[ -d "$WORK_DIR/playbook" ]]; then
    for path in site.yml plays group_vars ansible.cfg; do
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
      die "playbook 自动修复失败，请手动更新 plays/*.yml 和 group_vars/all.yml（备份在 $pb_backup）"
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
    ✔ 离线资源已解压到 k8s-pkgs/（Kubernetes $K8S_VERSION）
    ✔ Ansible 已离线安装到 k8s-ansible-venv/
    ✔ 机器清单模板已生成
${BOLD}═══════════════════════════════════════════════════════════════════${RESET}
  接下来你需要手动做两件事：

  【1】编辑机器清单（把示例 IP 换成你真实节点的 IP）：
      vim $WORK_DIR/inventory.ini
      只需要改 ansible_host= 后面的 IP，按实际节点数增删行。

  【2】正式部署（改完 IP 后执行）：
      bash $(basename -- "${BASH_SOURCE[0]}") --deploy
      会先检查 SSH 连通性和 playbook 语法，通过后开始安装。

  部署完成后在 master 节点执行：
      kubectl get nodes -o wide
      kubectl get pods -A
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
  [[ -f "$WORK_DIR/inventory.ini" ]] || return 1
  # playbook 允许以 bundle 解压出的子目录形式存在（快速路径内就地同步更新）
  local item
  if [[ -d "$WORK_DIR/playbook" ]]; then
    for item in site.yml plays group_vars ansible.cfg; do
      update_if_changed "$WORK_DIR/playbook/$item" "$WORK_DIR/$item"
    done
    log "已把 playbook/ 内容同步到部署目录"
  fi
  [[ -f "$WORK_DIR/site.yml" && -d "$WORK_DIR/plays" && -f "$WORK_DIR/group_vars/all.yml" ]] || return 1
  if [[ "$DEPLOY" == true ]]; then
    log "检测到资源与配置已就绪（$bundle_ver），跳过解包直接进入部署检查"
  else
    log "检测到资源与配置已就绪（$bundle_ver），跳过已完成的步骤：解压整合包、解压安装包/镜像包、Ansible 安装、清单模板"
    log "如需强制重新解压：删除 $pkgs_dir 目录后重跑本脚本"
  fi
  return 0
}

if resume_deploy_fast_path; then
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

if [[ "$DEPLOY" != true ]]; then
  print_next_steps
  exit 0
fi

check_playbook
check_group_vars
cd -- "$WORK_DIR"
log "检查控制机到所有节点的 SSH/Ansible 连通性"
run_ansible ansible all -i inventory.ini -m ping
log "检查 playbook 语法"
run_ansible ansible-playbook -i inventory.ini site.yml --syntax-check
log "开始执行 Kubernetes 完全离线部署"
run_ansible ansible-playbook -i inventory.ini site.yml
log "Ansible playbook 执行完成。请在 master 上执行 kubectl get nodes -o wide 和 kubectl get pods -A 检查集群"
