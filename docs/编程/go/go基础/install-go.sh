#!/usr/bin/env bash
# ============================================================
# Go 一键安装脚本
#
# 自动识别系统与架构，下载对应官方安装包并校验 SHA256，
# 安装后永久配置 PATH 环境变量与 GOPROXY 国内加速。
#
# 用法：
#   bash install-go.sh                     # 安装最新稳定版
#   bash install-go.sh --version 1.27.5    # 安装指定版本
#   bash install-go.sh --help
#
# 可选环境变量：
#   GO_VERSION     指定版本（等同 --version），如 1.27.5
#   GO_MIRROR      指定下载镜像地址（默认自动选源）
#   GO_INSTALL_DIR 安装目录（默认 /usr/local/go，无 sudo 权限时回退 ~/go-sdk）
# ============================================================
# 兼容 sh 启动：Ubuntu/Debian 的 /bin/sh 是 dash（ash），不支持 set -o pipefail、
# 数组和 [[ ... ]]；CentOS/Rocky 的 /bin/sh 虽是 bash，但统一走同一入口更保险。
# 本段只使用 POSIX 语法，必须排在任何 Bash 专属语法之前。
if [ -z "${BASH_VERSION:-}" ]; then
  if command -v bash >/dev/null 2>&1; then
    if [ -f "$0" ]; then
      exec bash "$0" "$@"
    fi
    printf '错误：无法定位脚本文件 %s，请改用 bash install-go.sh 执行。\n' "$0" >&2
    exit 1
  fi
  printf '错误：本脚本需要 Bash，当前系统未找到 bash，请先安装 bash 后重试。\n' >&2
  exit 1
fi
set -Eeuo pipefail

GOPROXY_VALUE="https://goproxy.cn,direct"
PROFILE_BLOCK_BEGIN="# >>> go environment (install-go.sh) >>>"
PROFILE_BLOCK_END="# <<< go environment (install-go.sh) <<<"

# ---------- 输出 ----------
c_red=""; c_green=""; c_yellow=""; c_gray=""; c_reset=""
if [[ -t 1 ]] && [[ -z "${NO_COLOR:-}" ]]; then
  c_red=$'\033[31m'; c_green=$'\033[32m'; c_yellow=$'\033[33m'
  c_gray=$'\033[90m'; c_reset=$'\033[0m'
fi
log()  { printf '%s\n' "$*"; }
info() { printf '%s>>>%s %s\n' "$c_green" "$c_reset" "$*"; }
warn() { printf '%s警告:%s %s\n' "$c_yellow" "$c_reset" "$*" >&2; }
die()  { printf '%s错误:%s %s\n' "$c_red" "$c_reset" "$*" >&2; exit 1; }

usage() {
  cat <<'EOF'
Go 一键安装脚本 —— 自动识别系统与架构，下载官方安装包并校验，永久配置环境变量与 GOPROXY 加速。

用法：
  bash install-go.sh [选项]
  sh install-go.sh [选项]      # 同样支持，会自动切换到 bash 并保留全部参数

支持的系统：
  RHEL 系：Rocky / RHEL / AlmaLinux / CentOS Stream / openEuler / Anolis
  Debian 系：Ubuntu / Debian
  macOS（Intel 与 Apple Silicon）
  架构：x86_64/amd64、aarch64/arm64
  注：Ubuntu/Debian 的 sh 是 dash，本脚本会自动切到 bash；RHEL 系的 sh 是 bash，可直接运行。

选项：
  --version <版本>   安装指定版本，必须完整三段，如 1.27.5 或 go1.27.5
                     （指定后不再弹出版本选择框）
  --mirror <地址>    指定下载镜像根地址，如 https://mirrors.aliyun.com/golang
                     （默认使用内置的官方源 + 国内镜像候选）
  -y, --yes          不弹版本选择框，直接装最新稳定版
                     （管道/CI/nohup 等非交互场景会自动启用）
  -h, --help         显示本帮助

环境变量：
  GO_VERSION         同 --version
  GO_MIRROR          同 --mirror
  GO_INSTALL_DIR     安装目录，默认 /usr/local/go；无 root/sudo 权限时自动回退 ~/go-sdk
  NO_COLOR           设置后禁用彩色输出

脚本执行流程：
  1. 识别系统（打印具体发行版，如 Rocky Linux 10.3 / Ubuntu 22.04.5 LTS）与架构
  2. 确定版本：未指定 --version 时弹出选择框，列出最近 10 个稳定版，
     直接回车 = 最新稳定版；也可输入序号或完整版本号，q 取消
  3. 从官方 JSON 接口取该文件的 SHA256；取不到校验值即终止，不做无校验安装
  4. 对所有候选下载源做测速（Range 拉取前 3MB 统计平均速度），按速度从快到慢排序
  5. 按排序结果依次下载，失败自动换下一个源
  6. 强制校验 SHA256，不一致立即终止
  7. 安装到目标目录（旧目录先删除，避免新旧文件混杂）
  8. 永久配置 PATH：root/sudo 写 /etc/profile.d/go.sh，同时写 ~/.bashrc、~/.zshrc
     （用标记块管理，重复执行整块替换，不会重复堆叠）
  9. 永久配置 GOPROXY：go env -w GOPROXY=https://goproxy.cn,direct
  10. 用 go run 跑一次真实编译做自检

示例：
  bash install-go.sh                                  # 弹出版本选择框
  sh install-go.sh                                    # 用 sh 启动也可以
  bash install-go.sh -y                               # 不弹框，直接装最新版
  bash install-go.sh --version 1.27.5                 # 装指定版本
  bash install-go.sh --mirror https://mirrors.aliyun.com/golang
  GO_INSTALL_DIR=/opt/go-sdk bash install-go.sh       # 装到自定义目录
  bash install-go.sh --help                           # 查看本说明

安装完成后：
  当前终端执行 source ~/.bashrc 或重新登录即可使用 go
  验证：go version && go env GOPROXY

备注：
  - 可重复执行：已装相同版本会跳过下载与安装，只刷新环境变量配置；
    指定其他版本则自动升级/降级，profile 标记块整块替换不堆叠
  - 测速会额外消耗每个源约 3MB 流量，源不可用时最多各等 15 秒
  - 缺少 curl/wget 时会直接给出对应包管理器（dnf/yum/apt-get/apk）的安装命令
EOF
}

# ---------- 参数解析 ----------
VERSION_ARG=""
MIRROR_ARG=""
ASSUME_YES=false
while [[ $# -gt 0 ]]; do
  case "$1" in
    --version)
      [[ $# -ge 2 ]] || die "--version 需要版本号参数"
      VERSION_ARG="$2"; shift 2 ;;
    --version=*) VERSION_ARG="${1#*=}"; shift ;;
    --mirror)
      [[ $# -ge 2 ]] || die "--mirror 需要镜像地址参数"
      MIRROR_ARG="$2"; shift 2 ;;
    --mirror=*) MIRROR_ARG="${1#*=}"; shift ;;
    -y|--yes) ASSUME_YES=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) die "未知参数：$1（用 --help 查看用法）" ;;
  esac
done

VERSION_ARG="${VERSION_ARG:-${GO_VERSION:-}}"
MIRROR_ARG="${MIRROR_ARG:-${GO_MIRROR:-}}"
# 非交互场景（管道、CI、nohup）不弹选择框，直接用最新版
if [[ ! -t 0 ]]; then
  ASSUME_YES=true
fi

# ---------- 依赖检查 ----------
need_cmd() { command -v "$1" >/dev/null 2>&1 || die "缺少命令 $1，请先安装"; }

# 精简安装的 RHEL 系（Rocky/RHEL/Alma/CentOS Stream）常缺 curl，
# 报错时直接给出对应包管理器的安装命令，避免用户自己猜。
pkg_hint() {
  local pkg="$1"
  if command -v dnf >/dev/null 2>&1; then
    printf 'dnf install -y %s' "$pkg"
  elif command -v yum >/dev/null 2>&1; then
    printf 'yum install -y %s' "$pkg"
  elif command -v apt-get >/dev/null 2>&1; then
    printf 'apt-get install -y %s' "$pkg"
  elif command -v apk >/dev/null 2>&1; then
    printf 'apk add --no-cache %s' "$pkg"
  else
    printf '用系统包管理器安装 %s' "$pkg"
  fi
}

if command -v curl >/dev/null 2>&1; then
  DOWNLOADER="curl"
  fetch() { curl -fsSL --connect-timeout 20 --max-time 60 "$1"; }
  download() { curl -fSL --connect-timeout 20 --retry 3 --retry-delay 2 -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  DOWNLOADER="wget"
  fetch() { wget -qO- --timeout=60 "$1"; }
  download() { wget -q --tries=3 --timeout=60 -O "$2" "$1"; }
else
  die "缺少下载工具 curl 或 wget，请先安装其一：$(pkg_hint curl)"
fi

if command -v sha256sum >/dev/null 2>&1; then
  sha256_of() { sha256sum "$1" | cut -d' ' -f1; }
elif command -v shasum >/dev/null 2>&1; then
  sha256_of() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
  die "缺少校验工具 sha256sum 或 shasum，无法校验安装包：$(pkg_hint coreutils)"
fi
# 脚本后续用到的核心命令一次查全，避免装到一半才报缺命令
for _cmd in tar uname sort mktemp awk sed grep tr cut head id; do
  need_cmd "$_cmd"
done

# ---------- 1. 识别系统与架构 ----------
OS="$(uname -s)"
ARCH_RAW="$(uname -m)"
case "$OS" in
  Linux)  GOOS="linux" ;;
  Darwin) GOOS="darwin" ;;
  *) die "不支持的操作系统：${OS}（仅支持 Linux 与 macOS）" ;;
esac
case "$ARCH_RAW" in
  x86_64|amd64)   GOARCH="amd64" ;;
  aarch64|arm64)  GOARCH="arm64" ;;
  *) die "不支持的架构：${ARCH_RAW}（仅支持 x86_64/amd64 与 aarch64/arm64）" ;;
esac

# 识别具体发行版：Rocky / Ubuntu / Debian / AlmaLinux / RHEL 等，
# 只用于展示，不参与安装逻辑；识别不到时退回内核名。
detect_distro() {
  local name="" id="" version_id=""
  if [[ "$GOOS" == "darwin" ]]; then
    name="$(sw_vers -productName 2>/dev/null || true)"
    version_id="$(sw_vers -productVersion 2>/dev/null || true)"
    [[ -n "$name" ]] || name="macOS"
    [[ -n "$version_id" ]] && printf '%s %s' "$name" "$version_id" || printf '%s' "$name"
    return 0
  fi
  if [[ -r /etc/os-release ]]; then
    # 只取值不 source，避免污染脚本变量
    name="$(sed -n 's/^PRETTY_NAME=//p' /etc/os-release | head -1 | tr -d "\"'" )"
    id="$(sed -n 's/^ID=//p' /etc/os-release | head -1 | tr -d "\"'" )"
    version_id="$(sed -n 's/^VERSION_ID=//p' /etc/os-release | head -1 | tr -d "\"'" )"
  fi
  if [[ -z "$name" ]]; then
    # 极老系统没有 os-release，退回发行版自带文件
    if [[ -r /etc/redhat-release ]]; then
      name="$(head -1 /etc/redhat-release)"
    elif [[ -r /etc/debian_version ]]; then
      name="Debian $(head -1 /etc/debian_version)"
    elif [[ -r /etc/alpine-release ]]; then
      name="Alpine $(head -1 /etc/alpine-release)"
    fi
  fi
  if [[ -z "$name" ]]; then
    printf '%s' "$OS"
    return 0
  fi
  # PRETTY_NAME 已含版本号时不重复追加
  if [[ -n "$version_id" && "$name" != *"$version_id"* ]]; then
    printf '%s %s' "$name" "$version_id"
  else
    printf '%s' "$name"
  fi
  [[ -n "$id" ]] && printf ' [%s]' "$id"
  return 0
}

DISTRO_NAME="$(detect_distro)"
info "系统：${DISTRO_NAME}（${GOOS}）  架构：${ARCH_RAW}（${GOARCH}）"

# ---------- 2. 确定版本 ----------
# 版本接口：优先国内可访问的 golang.google.cn，失败回退 go.dev
resolve_latest_version() {
  local body
  for endpoint in "https://golang.google.cn/VERSION?m=text" "https://go.dev/VERSION?m=text"; do
    body="$(fetch "$endpoint" 2>/dev/null || true)"
    body="$(printf '%s' "$body" | head -1 | tr -d '[:space:]')"
    if [[ "$body" =~ ^go[0-9]+\.[0-9]+(\.[0-9]+)?$ ]]; then
      printf '%s' "$body"
      return 0
    fi
  done
  return 1
}

# 取官方 JSON 里的稳定版列表（官方按版本降序排列，最新在前）
fetch_stable_versions() {
  local json out
  for endpoint in \
    "https://golang.google.cn/dl/?mode=json&include=all" \
    "https://go.dev/dl/?mode=json&include=all"; do
    json="$(fetch "$endpoint" 2>/dev/null || true)"
    [[ -n "$json" ]] || continue
    out="$(printf '%s' "$json" | tr -d ' \n\t' \
      | grep -o '"version":"go[0-9][0-9.]*","stable":true' \
      | sed 's/"version":"//; s/","stable":true//' \
      | grep -E '^go[0-9]+\.[0-9]+\.[0-9]+$')"
    if [[ -n "$out" ]]; then
      printf '%s\n' "$out"
      return 0
    fi
  done
  return 1
}

# 交互选择：展示最近若干个稳定版，回车=最新版；也可直接输入完整版本号
prompt_version() {
  local latest="$1" list="$2"
  local -a versions=()
  local line i choice

  while IFS= read -r line; do
    [[ -n "$line" ]] && versions+=("$line")
  done <<< "$list"

  local show_max=10
  local total="${#versions[@]}"
  [[ "$total" -gt 0 ]] || { printf '%s' "$latest"; return 0; }
  [[ "$total" -gt "$show_max" ]] && total="$show_max"

  printf '\n%s请选择要安装的 Go 版本%s（直接回车 = 最新稳定版 %s）\n' \
    "$c_green" "$c_reset" "$latest" >&2
  for (( i = 0; i < total; i++ )); do
    if (( i == 0 )); then
      printf '    %2d) %-12s %s（最新稳定版）%s\n' \
        "$((i + 1))" "${versions[i]}" "$c_gray" "$c_reset" >&2
    else
      printf '    %2d) %s\n' "$((i + 1))" "${versions[i]}" >&2
    fi
  done
  printf '    %s输入序号，或直接输入完整版本号（如 1.26.5）；q 取消%s\n' \
    "$c_gray" "$c_reset" >&2

  while true; do
    printf '%s请输入序号或版本号 [默认 1]: %s' "$c_green" "$c_reset" >&2
    if ! IFS= read -r choice; then
      # 读取失败（EOF）按默认值处理，避免卡住
      printf '\n' >&2
      printf '%s' "${versions[0]}"
      return 0
    fi
    choice="$(printf '%s' "$choice" | tr -d '[:space:]')"

    # 直接回车：最新版
    if [[ -z "$choice" ]]; then
      printf '%s' "${versions[0]}"
      return 0
    fi
    # 取消：用退出码 130 传递，避免在命令替换子 shell 里被吞掉
    if [[ "$choice" == "q" || "$choice" == "Q" ]]; then
      return 130
    fi
    # 纯数字：按序号取，上限是实际展示条数
    if [[ "$choice" =~ ^[0-9]+$ ]]; then
      if (( choice >= 1 && choice <= total )); then
        printf '%s' "${versions[choice - 1]}"
        return 0
      fi
      warn "序号超出范围，请输入 1-${total} 之间的数字"
      continue
    fi
    # 版本号：统一补 go 前缀（go 可有可无）
    if [[ "$choice" =~ ^(go)?[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
      printf 'go%s' "${choice#go}"
      return 0
    fi
    warn "输入无效：${choice}（请输入序号或完整三段版本号，如 1.26.5）"
  done
}

if [[ -n "$VERSION_ARG" ]]; then
  GOVERSION="go${VERSION_ARG#go}"
  [[ "$GOVERSION" =~ ^go[0-9]+\.[0-9]+\.[0-9]+$ ]] \
    || die "版本格式不正确：${VERSION_ARG}（必须写完整三段版本号，示例 1.27.5）"
  info "使用指定版本：$GOVERSION"
else
  LATEST_VERSION="$(resolve_latest_version || true)"
  [[ -n "$LATEST_VERSION" ]] || die "无法获取最新版本号，请用 --version 指定版本后重试"

  if [[ "$ASSUME_YES" == true ]]; then
    GOVERSION="$LATEST_VERSION"
    info "最新稳定版：$GOVERSION（非交互模式，自动选用）"
  else
    info "获取可选版本列表..."
    VERSION_LIST="$(fetch_stable_versions || true)"
    if [[ -z "$VERSION_LIST" ]]; then
      warn "获取版本列表失败，改用最新稳定版 ${LATEST_VERSION}"
      GOVERSION="$LATEST_VERSION"
    else
      # 取消时 prompt_version 返回 130，这里必须显式退出主脚本
      GOVERSION="$(prompt_version "$LATEST_VERSION" "$VERSION_LIST")" || {
        rc=$?
        if (( rc == 130 )); then
          die "已取消安装"
        fi
        die "版本选择失败（退出码 ${rc}）"
      }
      [[ -n "$GOVERSION" ]] || die "版本选择结果为空，请用 --version 指定版本后重试"
    fi
    info "选定版本：$GOVERSION"
  fi
fi

FILENAME="${GOVERSION}.${GOOS}-${GOARCH}.tar.gz"

# ---------- 3. 获取官方 SHA256 ----------
# 校验值只从官方 JSON 取，取不到就终止，不允许跳过校验安装。
fetch_expected_sha256() {
  local json sha
  # include=all 覆盖历史版本；默认 JSON 只列最新两个稳定版
  for endpoint in \
    "https://golang.google.cn/dl/?mode=json" \
    "https://go.dev/dl/?mode=json" \
    "https://golang.google.cn/dl/?mode=json&include=all" \
    "https://go.dev/dl/?mode=json&include=all"; do
    json="$(fetch "$endpoint" 2>/dev/null || true)"
    [[ -n "$json" ]] || continue
    sha="$(printf '%s' "$json" \
      | tr -d ' \n\t' \
      | sed 's/},{/}\n{/g' \
      | grep "\"filename\":\"${FILENAME}\"" \
      | sed -n 's/.*"sha256":"\([0-9a-f]\{64\}\)".*/\1/p' \
      | head -1)"
    if [[ -n "$sha" ]]; then
      printf '%s' "$sha"
      return 0
    fi
  done
  return 1
}

info "获取官方 SHA256 校验值..."
EXPECTED_SHA256="$(fetch_expected_sha256 || true)"
[[ -n "$EXPECTED_SHA256" ]] \
  || die "无法获取 ${FILENAME} 的官方 SHA256（官方接口不可达或该版本不存在此平台包），已终止安装"
log "    ${c_gray}${EXPECTED_SHA256}${c_reset}"

# ---------- 4. 选择安装目录与权限 ----------
SUDO=""
if [[ "$(id -u)" -eq 0 ]]; then
  SUDO=""
elif command -v sudo >/dev/null 2>&1 && sudo -n true >/dev/null 2>&1; then
  SUDO="sudo"
fi

INSTALL_DIR="${GO_INSTALL_DIR:-}"
if [[ -z "$INSTALL_DIR" ]]; then
  if [[ "$(id -u)" -eq 0 || -n "$SUDO" ]]; then
    INSTALL_DIR="/usr/local/go"
  else
    INSTALL_DIR="${HOME}/go-sdk"
    warn "当前用户无 root/sudo 权限，安装目录改为 ${INSTALL_DIR}"
  fi
fi
INSTALL_PARENT="$(dirname "$INSTALL_DIR")"
mkdir -p "$INSTALL_PARENT" 2>/dev/null || $SUDO mkdir -p "$INSTALL_PARENT" \
  || die "无法创建目录 $INSTALL_PARENT"
info "安装目录：$INSTALL_DIR"

# ---------- 5. 幂等：已装同版本则跳过下载 ----------
NEED_INSTALL=true
if [[ -x "${INSTALL_DIR}/bin/go" ]]; then
  current="$("${INSTALL_DIR}/bin/go" version 2>/dev/null | awk '{print $3}' || true)"
  if [[ "$current" == "$GOVERSION" ]]; then
    info "已安装相同版本 ${GOVERSION}，跳过下载与安装"
    NEED_INSTALL=false
  elif [[ -n "$current" ]]; then
    info "检测到已安装 ${current}，将升级到 ${GOVERSION}"
  fi
fi

# ---------- 6. 下载并校验 ----------
TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/install-go.XXXXXX")"
cleanup() { rm -rf -- "$TMP_DIR"; }
trap cleanup EXIT

if [[ "$NEED_INSTALL" == true ]]; then
  ARCHIVE="${TMP_DIR}/${FILENAME}"
  # 候选下载源：用户指定 > 官方源 > 阿里云镜像（实测文件与官方 SHA256 一致）
  if [[ -n "$MIRROR_ARG" ]]; then
    # 镜像地址通常直接拼文件名（国内镜像）；个别镜像沿用官方 /dl/ 前缀，两者都试
    SOURCES=("${MIRROR_ARG%/}/${FILENAME}" "${MIRROR_ARG%/}/dl/${FILENAME}")
  else
    SOURCES=(
      "https://go.dev/dl/${FILENAME}"
      "https://golang.google.cn/dl/${FILENAME}"
      "https://mirrors.aliyun.com/golang/${FILENAME}"
    )
  fi

  # ---------- 6.1 测速并按速度排序 ----------
  # curl：Range 拉前 3MB 统计平均速度（字节/秒）。
  # wget：无法输出速度，只探测可达性。
  # 不可达或超时的源记 0，排在最后但仍保留兜底。
  SPEED_TEST_BYTES=3145728
  if [[ "$DOWNLOADER" == "curl" ]]; then
    SPEED_MODE="speed"
  else
    SPEED_MODE="probe"
  fi

  speed_test_url() {
    local url="$1" out
    if [[ "$SPEED_MODE" == "speed" ]]; then
      out="$(curl -fsSL --connect-timeout 8 --max-time 15 \
        -r "0-$((SPEED_TEST_BYTES - 1))" -o /dev/null \
        -w '%{speed_download}' "$url" 2>/dev/null)" || { printf '0'; return 0; }
      out="${out%%.*}"
      [[ "$out" =~ ^[0-9]+$ ]] || out=0
      printf '%s' "$out"
    else
      # wget 无法直接输出速度，只探测可达性：可达记 1（并列时保持原顺序）
      if wget -q --spider --timeout=15 "$url" 2>/dev/null; then
        printf '1'
      else
        printf '0'
      fi
    fi
  }

  fmt_speed() {
    local b="$1"
    if [[ "$SPEED_MODE" == "probe" ]]; then
      if (( b > 0 )); then printf '可达'; else printf '不可用'; fi
      return 0
    fi
    if (( b <= 0 )); then
      printf '不可用'
    elif (( b >= 1048576 )); then
      printf '%d.%d MB/s' $(( b / 1048576 )) $(( (b % 1048576) * 10 / 1048576 ))
    elif (( b >= 1024 )); then
      printf '%d.%d KB/s' $(( b / 1024 )) $(( (b % 1024) * 10 / 1024 ))
    else
      printf '%d B/s' "$b"
    fi
  }

  if [[ "$SPEED_MODE" == "speed" ]]; then
    info "测速 ${#SOURCES[@]} 个下载源（各拉取约 3MB）..."
  else
    info "检测 ${#SOURCES[@]} 个下载源可达性（wget 模式不测速度）..."
  fi
  speed_file="${TMP_DIR}/speed.tsv"
  : > "$speed_file"
  idx=0
  for url in "${SOURCES[@]}"; do
    sp="$(speed_test_url "$url")"
    printf '%s\t%s\t%s\n' "$sp" "$idx" "$url" >> "$speed_file"
    log "    $(printf '%-12s' "$(fmt_speed "$sp")") ${c_gray}${url}${c_reset}"
    idx=$((idx + 1))
  done

  # 数值降序；-s 稳定排序，速度相同的源保持原定义顺序
  sort -s -t "$(printf '\t')" -k1,1nr -o "$speed_file" "$speed_file"
  SORTED_SOURCES=()
  while IFS="$(printf '\t')" read -r sp _idx url; do
    SORTED_SOURCES+=("$url")
  done < "$speed_file"

  best_url="${SORTED_SOURCES[0]}"
  best_speed="$(head -1 "$speed_file" | cut -f1)"
  if [[ "$SPEED_MODE" == "probe" ]]; then
    if (( best_speed > 0 )); then
      info "已选首个可达源：${best_url}"
    else
      warn "所有源均不可达，仍按默认顺序尝试下载"
    fi
  elif (( best_speed > 0 )); then
    info "已选最快源：$(fmt_speed "$best_speed")  ${best_url}"
  else
    warn "所有源测速均不可用，仍按默认顺序尝试下载"
  fi

  # ---------- 6.2 按测速顺序下载 ----------
  downloaded=false
  for url in "${SORTED_SOURCES[@]}"; do
    info "下载 ${url}"
    if download "$url" "$ARCHIVE"; then
      downloaded=true
      break
    fi
    warn "下载失败，换下一个源"
  done
  [[ "$downloaded" == true ]] || die "所有下载源均失败，请检查网络或用 --mirror 指定镜像"

  info "校验 SHA256..."
  ACTUAL_SHA256="$(sha256_of "$ARCHIVE")"
  if [[ "$ACTUAL_SHA256" != "$EXPECTED_SHA256" ]]; then
    die "SHA256 校验失败，文件损坏或被篡改
  期望：${EXPECTED_SHA256}
  实际：${ACTUAL_SHA256}"
  fi
  log "    ${c_gray}校验通过${c_reset}"

  # ---------- 7. 安装 ----------
  info "安装到 ${INSTALL_DIR}"
  # 官方包固定解压出 go/ 目录，先解到临时目录再移动，安装目录名任意都正确
  extract_dir="${TMP_DIR}/extract"
  mkdir -p "$extract_dir"
  tar -C "$extract_dir" -xzf "$ARCHIVE"
  [[ -x "${extract_dir}/go/bin/go" ]] \
    || die "安装包结构异常：未找到 go/bin/go"
  if [[ -d "$INSTALL_DIR" ]]; then
    # 官方安装方式要求先删除旧目录，避免新旧文件混杂
    $SUDO rm -rf -- "$INSTALL_DIR"
  fi
  $SUDO mv "${extract_dir}/go" "$INSTALL_DIR"
  [[ -x "${INSTALL_DIR}/bin/go" ]] \
    || die "安装失败：${INSTALL_DIR}/bin/go 不存在"
  if [[ -n "$SUDO" || "$(id -u)" -eq 0 ]]; then
    $SUDO chmod -R a+rX "$INSTALL_DIR" 2>/dev/null || true
  fi
fi

GO_BIN="${INSTALL_DIR}/bin/go"

# ---------- 8. 永久配置 PATH ----------
# 系统级：/etc/profile.d/go.sh（root 或 sudo 可写时）
# 用户级：~/.bashrc 与 ~/.zshrc
write_profile() {
  local target="$1" use_sudo="$2" tmp
  tmp="$(mktemp)"
  cat > "$tmp" <<EOF
${PROFILE_BLOCK_BEGIN}
export GOROOT=${INSTALL_DIR}
export GOPATH=\${GOPATH:-\$HOME/go}
export PATH=\$GOROOT/bin:\$GOPATH/bin:\$PATH
${PROFILE_BLOCK_END}
EOF
  if [[ "$use_sudo" == "sudo" ]]; then
    $SUDO tee "$target" >/dev/null < "$tmp"
  else
    cat "$tmp" > "$target"
  fi
  rm -f -- "$tmp"
}

profile_written=()
SYSTEM_PROFILE="/etc/profile.d/go.sh"
if [[ "$(id -u)" -eq 0 || -n "$SUDO" ]]; then
  if write_profile "$SYSTEM_PROFILE" "sudo" 2>/dev/null; then
    profile_written+=("$SYSTEM_PROFILE")
  fi
fi
for rc in "${HOME}/.bashrc" "${HOME}/.zshrc"; do
  # 仅在文件已存在或当前 shell 为 zsh 时写 .zshrc，避免凭空创建无用文件
  if [[ "$rc" == *".zshrc" && ! -f "$rc" && "${SHELL:-}" != *zsh ]]; then
    continue
  fi
  if [[ ! -f "$rc" ]]; then
    : > "$rc"
  fi
  if grep -qF "$PROFILE_BLOCK_BEGIN" "$rc" 2>/dev/null; then
    # 已有标记块：整块替换，保证重复执行不堆叠、路径变更能生效
    strip_block() {
      local file="$1"
      awk -v b="$PROFILE_BLOCK_BEGIN" -v e="$PROFILE_BLOCK_END" '
        index($0, b) { skip = 1 }
        !skip { print }
        index($0, e) { skip = 0 }
      ' "$file"
    }
    tmp_rc="$(mktemp)"
    strip_block "$rc" > "$tmp_rc"
    cat "$tmp_rc" > "$rc"
    rm -f -- "$tmp_rc"
  fi
  write_profile "$rc" "no"
  profile_written+=("$rc")
done

if [[ ${#profile_written[@]} -eq 0 ]]; then
  warn "未能写入任何环境变量配置文件，请手动把 ${INSTALL_DIR}/bin 加入 PATH"
else
  info "已写入 PATH 配置："
  for f in "${profile_written[@]}"; do
    log "    ${c_gray}${f}${c_reset}"
  done
fi

# ---------- 9. 永久配置 GOPROXY ----------
# go env -w 写入用户级 env 配置文件（默认 ~/.config/go/env），本身就是永久生效
info "配置 GOPROXY=${GOPROXY_VALUE}"
"$GO_BIN" env -w "GOPROXY=${GOPROXY_VALUE}" \
  || die "写入 GOPROXY 失败"
# 显式记录 GOENV 路径，方便用户后续查看/修改
GOENV_FILE="$("$GO_BIN" env GOENV)"

# ---------- 10. 验证 ----------
info "验证安装结果"
log "    $("$GO_BIN" version)"
log "    GOROOT=$("$GO_BIN" env GOROOT)"
log "    GOPATH=$("$GO_BIN" env GOPATH)"
log "    GOPROXY=$("$GO_BIN" env GOPROXY)"
log "    GOENV=${GOENV_FILE}"

# 用新环境跑一次真实编译，确认工具链可用
verify_dir="${TMP_DIR}/verify"
mkdir -p "$verify_dir"
cat > "${verify_dir}/main.go" <<'EOF'
package main

import "fmt"

func main() { fmt.Println("go toolchain ok") }
EOF
if (cd "$verify_dir" && "$GO_BIN" mod init verify >/dev/null 2>&1 \
    && verify_out="$("$GO_BIN" run . 2>/dev/null)" \
    && [[ "$verify_out" == *"go toolchain ok"* ]]); then
  log "    ${c_gray}编译运行自检通过${c_reset}"
else
  warn "编译自检未通过（工具链已安装，但 go run 未成功），请手动执行 go version 与 go env 检查"
fi

printf '\n%s安装完成%s\n' "$c_green" "$c_reset"
log "当前终端立即生效："
tilde='~'
for f in "${profile_written[@]}"; do
  display="$f"
  case "$f" in
    "${HOME}"/*) display="${tilde}/${f#"${HOME}"/}" ;;
  esac
  log "    source ${display}"
done
log "    或直接重新登录终端"
log "验证："
log "    go version"
log "    go env GOPROXY"
