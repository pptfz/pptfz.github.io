// ============================================================
// k8s-offline-install 交互式版 —— Ansible 完全离线资源收集器
// 支持生成清单、加速检测、镜像和安装包下载打包，不执行 Kubernetes 安装
//
// 交互流程：1=生成清单及可选安装包 / 2=检测及下载镜像 / 3=按上次配置下载安装包
// 运行方式：go run k8s-offline-install.go（无需编译二进制）
//
// 彩色输出：终端（TTY）自动 ANSI 着色；管道/重定向时自动退化为纯文本，
// 避免重定向到文件出现转义乱码；设置 NO_COLOR 环境变量亦可强制禁色
//
// 版本校验（失败给明确原因，最多重试 3 次，超过退出）：
//  1. 格式：vX.Y.Z / X.Y.Z（完整版本）或 vX.Y / X.Y（minor，自动解析最新补丁号）
//  2. 最低支持版本：1.25（低于拒绝）
//  3. 官方存在性：查询 dl.k8s.io 官方发布源（1.2999 这类不存在的版本直接报错）
//
// 插件扩展方式（接口注册表，不写死映射）：
//
//	新增插件 = 实现 Plugin 接口 + 在 pluginRegistry 中注册一行
//	镜像清单不在代码里写死：运行时从插件官方部署清单实时提取 image 字段
//
// k8s 镜像数据：运行时抓取该精确版本 git tag 的 kubeadm constants.go，
// 解析 etcd/coredns/pause 官方常量（随版本动态对应，官方数据源）
// ============================================================
package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// ==================== 版本策略 ====================
const (
	minSupportedMinor  = 25 // 最低支持版本：1.25
	eolMaxMinor        = 34 // 1.25~1.34 上游已停止维护
	maintainedMinMinor = 35 // 当前官方维护分支起点
	maintainedMaxMinor = 37 // 当前官方维护分支终点（本工具已验证上限）
	maxRetries         = 3  // 输入校验失败最多重试次数
)

var errNavigateBack = errors.New("返回上一步")

var (
	reFull       = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	reMinor      = regexp.MustCompile(`^v?(\d+)\.(\d+)$`)
	reImageField = regexp.MustCompile(`(?m)^[ \t]*(?:-[ \t]+)?image[ \t]*:[ \t]*["']?([^ \t\r\n"'#]+)`)
	reANSI       = regexp.MustCompile(`\033\[[0-9;]*m`) // 匹配 ANSI 颜色转义序列
)

// ==================== 终端彩色输出（零依赖 ANSI）====================
// 仅在直连终端时着色：os.Stdout / os.Stderr 各自检测是否为字符设备（TTY），
// 管道、重定向到文件时自动输出纯文本；NO_COLOR 环境变量可强制禁色
const (
	cReset = "\033[0m"
	cRed   = "\033[31m" // 错误 / 致命提示
	cGreen = "\033[32m" // 成功 / 兼容性在列 / 镜像 tag
	cYel   = "\033[33m" // 警告 / 校验失败 / 重试提示
	cBlue  = "\033[34m" // 镜像名
	cCyan  = "\033[36m" // 标题 / 状态行 / 交互提示
	cGray  = "\033[90m" // 次要信息（用途说明、注释）
	cBold  = "\033[1m"
)

var colorOut, colorErr bool // 两条输出流各自是否启用颜色

func initColor() {
	if os.Getenv("NO_COLOR") != "" {
		return
	}
	colorOut = isTerminal(os.Stdout)
	colorErr = isTerminal(os.Stderr)
}

func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// cOut / cErr：按目标输出流决定是否包 ANSI 颜色（非 TTY 时原样返回）
func cOut(code, s string) string {
	if !colorOut {
		return s
	}
	return code + s + cReset
}

func cErr(code, s string) string {
	if !colorErr {
		return s
	}
	return code + s + cReset
}

// splitImageTag 按最后一个冒号拆出镜像名与 tag（registry 段可能含冒号，不能取第一个）
func splitImageTag(img string) (string, string) {
	if i := strings.LastIndex(img, ":"); i >= 0 {
		return img[:i], img[i+1:]
	}
	return img, ""
}

// padTo 按"可见宽度"补空格到指定列宽。
// ANSI 转义序列不可见但占字节，Go 的 %-Ns 会把它计入宽度导致表格错位，
// 所以彩色字符串必须用本函数手动补齐（按剔除转义序列后的字符数计算）
func padTo(s string, width int) string {
	visible := utf8.RuneCountInString(reANSI.ReplaceAllString(s, ""))
	if pad := width - visible; pad > 0 {
		return s + strings.Repeat(" ", pad)
	}
	return s
}

type Version struct {
	Major, Minor, Patch int
	Raw                 string // v1.37.4 规范形式
}

// kubeProxyPolicy 按官方功能成熟度选择模式，而不是把某个模式误认为所有版本的默认值：
//   - v1.29 引入 nftables Alpha，v1.31 Beta，v1.33 GA；
//   - v1.31 起官方文章将 nftables 称为更佳模式并建议具备条件的用户使用；
//   - 本工具只支持 iptables/nftables，不保留其他代理后端。
func kubeProxyPolicy(v *Version) (mode, reason, systemPackage string) {
	if v != nil && v.Minor >= 31 {
		switch {
		case v.Minor >= 36:
			reason = "官方推荐 nftables；v1.36+ 包含此前未全部回移植的性能和扩展性修复"
		case v.Minor >= 33:
			reason = "nftables 自 v1.33 起 GA，功能完整且适用于生产环境"
		default:
			reason = "nftables 自 v1.31 起 Beta 且特性门控默认开启，官方文章将其称为更佳模式"
		}
		return "nftables", reason, "nftables"
	}
	if v != nil && v.Minor >= 29 {
		reason = "v1.29-v1.30 的 nftables 仍为 Alpha，自动安装使用稳定的 iptables"
	} else {
		reason = "该版本没有 nftables 后端，自动安装使用稳定的 iptables"
	}
	return "iptables", reason, "iptables"
}

func resolveKubeProxyPolicy(v *Version) (mode, reason, systemPackage string, err error) {
	return resolveKubeProxyPolicyState(nil, v)
}

// resolveKubeProxyPolicyState 在自动策略基础上叠加两层用户选择：
// ① KUBE_PROXY_MODE 环境变量（非交互）② GenerationState.KubeProxyMode（向导选择）。
// 均未设置时按 Kubernetes 版本自动推荐（v1.33+ nftables GA → nftables）。
func resolveKubeProxyPolicyState(state *GenerationState, v *Version) (mode, reason, systemPackage string, err error) {
	if v == nil {
		return "", "", "", fmt.Errorf("缺少 Kubernetes 版本，无法判断 kube-proxy 模式")
	}
	mode, reason, systemPackage = kubeProxyPolicy(v)
	userMode, isUser := effectiveKubeProxyMode(state, v)
	if isUser && userMode != "" {
		if userMode == "nftables" && v.Minor < 31 {
			return "", "", "", fmt.Errorf("K8s %s 的 nftables 尚处于 Alpha 或不可用；自动配置仅从 v1.31 起支持，请使用 auto/iptables", v.Raw)
		}
		override := strings.ToLower(strings.TrimSpace(os.Getenv("KUBE_PROXY_MODE")))
		if override == userMode {
			reason = "用户通过 KUBE_PROXY_MODE 显式覆盖自动策略"
		} else if userMode != mode {
			reason = fmt.Sprintf("用户在向导中选择 %s（该版本自动推荐为 %s，两种模式官方均支持）", userMode, mode)
		} else {
			reason = fmt.Sprintf("用户在向导中确认使用自动推荐的 %s", userMode)
		}
		// 模式与系统包同名（iptables/iptables、nftables/nftables），必须同步覆盖，
		// 否则用户选 iptables 时 RPM 仍按自动策略装 nftables 包
		mode, systemPackage = userMode, userMode
	}
	return mode, reason, systemPackage, nil
}

func kubeadmConfigAPIVersion(v *Version) string {
	if v != nil && v.Minor >= 31 {
		return "v1beta4"
	}
	return "v1beta3"
}

type ImageEntry struct {
	Component  string // 组件名
	Image      string // 完整镜像地址（含 tag）
	Usage      string // 用途说明
	MasterOnly bool   // true=仅 master；false=所有节点
}

type FileEntry struct {
	Desc    string // 文件用途
	URL     string // 下载地址
	ApplyOn string // 适用节点（master = 仅 master 上 kubectl apply）
}

type PluginResult struct {
	Name        string
	Version     string
	Note        string      // 兼容性/查询结论
	ManifestURL string      // 官方部署清单地址（离线 apply 用）
	Files       []FileEntry // 需要提前下载的文件（部署清单等，按适用节点区分）
	Images      []ImageEntry
}

type UCloudConfig struct {
	Enabled            bool   `yaml:"enabled"`
	AccelerationDomain string `yaml:"acceleration_domain"`
	TargetRepository   string `yaml:"target_repository"`
	PublicKeyRef       string `yaml:"public_key"`
	PrivateKeyRef      string `yaml:"private_key"`
	ProjectID          string `yaml:"project_id"`
	PublicKey          string `yaml:"-"`
	PrivateKey         string `yaml:"-"`
}

type AcceleratedImage struct {
	Scope       string // master=仅 master；all=master 和 node；node=仅 node
	Original    string
	Accelerated string
}

const (
	outputDirectory       = "output"
	archiveDirectory      = outputDirectory + "/archives"
	manifestDirectory     = outputDirectory + "/manifests"
	generationStateFile   = manifestDirectory + "/k8s-offline-install-state.yaml"
	acceleratedImagesFile = manifestDirectory + "/accelerated-images.tsv"
	markdownManifestFile  = manifestDirectory + "/k8s-offline-install.md"
)

type GenerationState struct {
	Arch                 string `yaml:"arch"`
	KubernetesVersion    string `yaml:"kubernetes_version"`
	Plugin               string `yaml:"plugin"`
	PluginVersion        string `yaml:"plugin_version"`
	PluginManifest       string `yaml:"plugin_manifest,omitempty"`
	AccelerationProvider string `yaml:"acceleration_provider"`
	PackageTarget        string `yaml:"package_target,omitempty"`
	// KubeProxyMode 记录用户在向导中对 kube-proxy 模式的显式选择
	// （nftables/iptables）。空 = 未选择过，走按版本自动推荐的默认值。
	KubeProxyMode string `yaml:"kube_proxy_mode,omitempty"`
	GeneratedAt   string `yaml:"generated_at"`
}

// PackageTarget 描述客户节点的实际操作系统。依赖包必须在同系统、同主版本、
// 同架构的容器里解析，不能用收集机（例如 macOS）的包替代。
type PackageTarget struct {
	ID     string
	Name   string
	Family string // rpm 或 deb
	Image  string
}

type PackageResource struct {
	Path        string `yaml:"path"`
	URL         string `yaml:"url"`
	Description string `yaml:"description"`
}

type OfflinePackagePlan struct {
	KubernetesVersion       string            `yaml:"kubernetes_version"`
	Arch                    string            `yaml:"arch"`
	Target                  string            `yaml:"target"`
	TargetName              string            `yaml:"target_name"`
	PackageFamily           string            `yaml:"package_family"`
	CollectorImage          string            `yaml:"collector_image"`
	KubeProxyMode           string            `yaml:"kube_proxy_mode"`
	KubeProxyModeReason     string            `yaml:"kube_proxy_mode_reason"`
	KubeProxySystemPackage  string            `yaml:"kube_proxy_system_package"`
	KubeadmConfigAPIVersion string            `yaml:"kubeadm_config_api_version"`
	ContainerdVersion       string            `yaml:"containerd_version"`
	RuncVersion             string            `yaml:"runc_version"`
	CNIVersion              string            `yaml:"cni_plugins_version"`
	NerdctlVersion          string            `yaml:"nerdctl_version"`
	ComponentCompatNote     string            `yaml:"component_compat_note,omitempty"`
	Plugin                  string            `yaml:"plugin"`
	PluginVersion           string            `yaml:"plugin_version"`
	Resources               []PackageResource `yaml:"resources"`
}

var packageTargetRegistry = []PackageTarget{
	{ID: "rocky10", Name: "Rocky / Alma / RHEL 10（RPM）", Family: "rpm", Image: "m.daocloud.io/docker.io/library/rockylinux:10"},
	{ID: "rocky9", Name: "Rocky / Alma / RHEL 9（RPM）", Family: "rpm", Image: "m.daocloud.io/docker.io/library/rockylinux:9"},
	{ID: "rocky8", Name: "Rocky / Alma / RHEL 8（RPM）", Family: "rpm", Image: "m.daocloud.io/docker.io/library/rockylinux:8"},
	{ID: "ubuntu24.04", Name: "Ubuntu 24.04（DEB）", Family: "deb", Image: "m.daocloud.io/docker.io/library/ubuntu:24.04"},
	{ID: "ubuntu22.04", Name: "Ubuntu 22.04（DEB）", Family: "deb", Image: "m.daocloud.io/docker.io/library/ubuntu:22.04"},
	{ID: "debian12", Name: "Debian 12（DEB）", Family: "deb", Image: "m.daocloud.io/docker.io/library/debian:12"},
	{ID: "kylin-v10-sp3", Name: "银河麒麟高级服务器 V10 SP3（RPM）", Family: "rpm", Image: "cr.kylinos.cn/kylin/kylin-server-platform:v10sp3"},
	{ID: "kylin-v10-sp3-2403", Name: "银河麒麟高级服务器 V10 SP3 2403（RPM）", Family: "rpm", Image: "cr.kylinos.cn/kylin/kylin-server-platform:v10sp3-2403"},
	{ID: "kylin-v10-sp2", Name: "银河麒麟高级服务器 V10 SP2（RPM）", Family: "rpm", Image: "cr.kylinos.cn/kylin/kylin-server-platform:v10sp2"},
	{ID: "kylin-v10-sp1", Name: "银河麒麟高级服务器 V10 SP1（RPM）", Family: "rpm", Image: "cr.kylinos.cn/kylin/kylin-server-platform:v10sp1"},
}

type packageTargetGroup struct {
	ID        string
	Name      string
	TargetIDs []string
}

var packageTargetGroups = []packageTargetGroup{
	{ID: "rhel", Name: "RHEL 系列（Rocky / Alma / RHEL，RPM）", TargetIDs: []string{"rocky10", "rocky9", "rocky8"}},
	{ID: "deb", Name: "Ubuntu / Debian（DEB）", TargetIDs: []string{"ubuntu24.04", "ubuntu22.04", "debian12"}},
	{ID: "kylin", Name: "银河麒麟高级服务器（RPM）", TargetIDs: []string{"kylin-v10-sp3", "kylin-v10-sp3-2403", "kylin-v10-sp2", "kylin-v10-sp1"}},
}

func loadGenerationState() (*GenerationState, error) {
	body, err := os.ReadFile(generationStateFile)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取上次生成状态失败：%v", err)
	}
	var state GenerationState
	if err := yaml.Unmarshal(body, &state); err != nil {
		return nil, fmt.Errorf("解析上次生成状态失败：%v", err)
	}
	return &state, nil
}

func saveGenerationState(state *GenerationState) error {
	body, err := yaml.Marshal(state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(manifestDirectory, 0o755); err != nil {
		return err
	}
	return os.WriteFile(generationStateFile, body, 0o644)
}

func sameGeneration(state *GenerationState, arch, version, plugin, provider string) bool {
	return state != nil && state.Arch == arch && state.KubernetesVersion == version &&
		state.Plugin == plugin && state.AccelerationProvider == provider
}

// effectiveKubeProxyMode 计算本次实际生效的 kube-proxy 模式：
// 优先级：KUBE_PROXY_MODE 环境变量（非交互覆盖）> state 里用户上次的选择 > 按版本自动推荐。
// 返回 (mode, isUserChoice)；isUserChoice 区分"用户显式选了"和"自动推荐"，
// 用于提示语与 reason 文案。
func effectiveKubeProxyMode(state *GenerationState, v *Version) (string, bool) {
	override := strings.ToLower(strings.TrimSpace(os.Getenv("KUBE_PROXY_MODE")))
	if override == "iptables" || override == "nftables" {
		if override == "nftables" && v != nil && v.Minor < 31 {
			return "", false // 非法组合由 resolveKubeProxyPolicy 统一报错
		}
		return override, true
	}
	if state != nil && (state.KubeProxyMode == "iptables" || state.KubeProxyMode == "nftables") {
		return state.KubeProxyMode, true
	}
	mode, _, _ := kubeProxyPolicy(v)
	return mode, false
}

func generationOutputsExist(provider string) bool {
	if _, err := os.Stat(markdownManifestFile); err != nil {
		return false
	}
	if provider != "" {
		if _, err := os.Stat(acceleratedImagesFile); err != nil {
			return false
		}
	}
	return true
}

// ==================== 插件接口（可扩展注册表）====================
// 新增插件：实现以下接口 + 在 pluginRegistry 注册一行即可，选项列表/镜像映射自动生效
type Plugin interface {
	Name() string                                           // 选项名（用户输入用）
	Desc() string                                           // 展示用一句话说明
	Resolve(v *Version, arch string) (*PluginResult, error) // 按版本解析镜像清单
}

var pluginRegistry = []Plugin{
	flannelPlugin{},
	calicoPlugin{},
}

// ==================== GitHub 加速（gh-proxy 优先，直连兜底）====================
// 国内直连 GitHub 下载 release 附件/raw 文件常年超时或中途停滞（实测 raw.githubusercontent.com
// 直连 25 秒无响应、containerd 30MB 附件连续 60 秒无数据）。gh-proxy 是前缀代理：
// 只需在原始地址前拼 https://gh-proxy.org/，实测：
//   - release 附件支持 Range 断点续传（返回 206 + content-range + accept-ranges: bytes）
//   - raw.githubusercontent.com 与 api.github.com 同样可代理
//   - 文件不存在时透传 404（不会被代理"假装成功"）
//
// 因此所有 GitHub 域名统一"先走 gh-proxy、失败再回退直连"，
// 非 GitHub 域名（dl.k8s.io / pkgs.k8s.io / docs.tigera.io 等）不代理，保持原地址。
//
// 环境变量 GH_PROXY_PREFIX 可覆盖默认前缀；设为空字符串或 off 表示禁用加速（只用直连）。
const defaultGHProxyPrefix = "https://gh-proxy.org/"

// isGitHubHost 判断域名是否属于需要加速的 GitHub 系域名
func isGitHubHost(host string) bool {
	host = strings.ToLower(host)
	switch host {
	case "github.com", "www.github.com", "api.github.com",
		"raw.githubusercontent.com", "objects.githubusercontent.com",
		"codeload.github.com":
		return true
	}
	return strings.HasSuffix(host, ".githubusercontent.com")
}

// ghProxyPrefix 返回当前生效的加速前缀；第二个返回值表示加速是否启用
func ghProxyPrefix() (string, bool) {
	prefix, ok := os.LookupEnv("GH_PROXY_PREFIX")
	if !ok {
		return defaultGHProxyPrefix, true
	}
	prefix = strings.TrimSpace(prefix)
	if prefix == "" || strings.EqualFold(prefix, "off") {
		return "", false
	}
	if !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix, true
}

// ghProxyCandidates 返回按优先级排列的候选下载地址：
// GitHub 域名 → [加速地址, 官方直连]；其他域名 → [原地址]。
// 已带加速前缀的地址原样返回，避免重复拼接。
func ghProxyCandidates(rawURL string) []string {
	u, err := url.Parse(rawURL)
	if err != nil || !isGitHubHost(u.Hostname()) {
		return []string{rawURL}
	}
	prefix, enabled := ghProxyPrefix()
	if !enabled || strings.HasPrefix(rawURL, prefix) {
		return []string{rawURL}
	}
	return []string{prefix + rawURL, rawURL}
}

// candidateLabel 候选地址的简短说明（用于日志）
func candidateLabel(candidate, rawURL string) string {
	if candidate == rawURL {
		return "官方直连"
	}
	return "gh-proxy 加速"
}

// ==================== HTTP 工具（带重试，适配不稳定网络）====================
// httpGet 按候选地址依次尝试（GitHub 域名先走 gh-proxy 再回退直连），
// 单个候选内部仍按 maxAttempts 重试；404 在单个候选内不重试（明确的"不存在"），
// 但会继续尝试下一个候选——避免代理未同步新版本时把真实存在的文件误判为不存在。
func httpGet(rawURL string, timeout time.Duration, maxAttempts int) ([]byte, error) {
	var lastErr error
	for _, candidate := range ghProxyCandidates(rawURL) {
		body, err := httpGetOnce(candidate, timeout, maxAttempts)
		if err == nil {
			return body, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func httpGetOnce(candidate string, timeout time.Duration, maxAttempts int) ([]byte, error) {
	var lastErr error
	client := &http.Client{Timeout: timeout}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> 请求重试（第 %d/%d 次）：%s", attempt, maxAttempts, candidate)))
			time.Sleep(2 * time.Second)
		}
		resp, err := client.Get(candidate)
		if err != nil {
			lastErr = err
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			if resp.StatusCode == http.StatusNotFound {
				return nil, lastErr // 404 不重试：明确的"不存在"
			}
			continue
		}
		return body, nil
	}
	return nil, lastErr
}

// ==================== 官方版本存在性与解析 ====================
// dl.k8s.io 官方发布源：HEAD 请求该版本的 kubeadm 二进制路径，
// 存在返回 200、不存在返回 404（HEAD 只传响应头，不下载文件本体）
func officialVersionExists(raw, arch string) bool {
	client := &http.Client{Timeout: 20 * time.Second}
	url := fmt.Sprintf("https://dl.k8s.io/release/%s/bin/linux/%s/kubeadm", raw, arch)
	resp, err := client.Head(url)
	if err != nil {
		// 网络异常时不误判为不存在：按存在处理，后续常量解析会再次验证
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> 官方存在性检查网络异常（%v），跳过该项", err)))
		return true
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// stable-1.N.txt → 该分支最新补丁版本号
func resolveLatestPatch(minor int) (string, error) {
	body, err := httpGet(fmt.Sprintf("https://dl.k8s.io/release/stable-1.%d.txt", minor), 20*time.Second, 3)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(string(body))
	if !reFull.MatchString(s) {
		return "", fmt.Errorf("官方响应不是版本号：%q", s)
	}
	return s, nil
}

// parseVersion 解析 + 三重校验（格式 → 最低版本 → 官方存在性）
func parseVersion(input, arch string) (*Version, error) {
	s := strings.TrimSpace(input)
	if m := reFull.FindStringSubmatch(s); m != nil {
		major, minor, patch := atoi(m[1]), atoi(m[2]), atoi(m[3])
		if major != 1 {
			return nil, fmt.Errorf("仅支持 k8s v1.x 系列，收到：v%s", s)
		}
		if minor < minSupportedMinor {
			return nil, fmt.Errorf("k8s 1.%d 低于最低支持版本 1.%d，不再支持", minor, minSupportedMinor)
		}
		raw := fmt.Sprintf("v%d.%d.%d", major, minor, patch)
		if !officialVersionExists(raw, arch) {
			return nil, fmt.Errorf("版本 %s 在 Kubernetes 官方发布源（dl.k8s.io）中不存在，请核对版本号", raw)
		}
		return &Version{major, minor, patch, raw}, nil
	}
	if m := reMinor.FindStringSubmatch(s); m != nil {
		major, minor := atoi(m[1]), atoi(m[2])
		if major != 1 {
			return nil, fmt.Errorf("仅支持 k8s v1.x 系列，收到：v%s", s)
		}
		if minor < minSupportedMinor {
			return nil, fmt.Errorf("k8s 1.%d 低于最低支持版本 1.%d，不再支持", minor, minSupportedMinor)
		}
		// 官方存在性：stable-1.N.txt 404 即该分支不存在（如 1.2999）
		latest, err := resolveLatestPatch(minor)
		if err != nil {
			if strings.Contains(err.Error(), "404") {
				return nil, fmt.Errorf("k8s 分支 1.%d 在官方发布源中不存在（如 %s 这类版本号并非真实版本），请核对", minor, s)
			}
			return nil, fmt.Errorf("无法联网解析 1.%d 分支最新补丁号（%v），请改输完整版本号如 v1.%d.0", minor, err, minor)
		}
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 输入为 minor，已解析官方分支最新补丁版：1.%d → %s", minor, latest)))
		mm := reFull.FindStringSubmatch(latest)
		return &Version{atoi(mm[1]), atoi(mm[2]), atoi(mm[3]), latest}, nil
	}
	return nil, fmt.Errorf("版本格式不正确：%s\n正确格式：v1.37.4（完整版本，推荐）或 1.37（minor，自动解析最新补丁号）", input)
}

func atoi(s string) int {
	n := 0
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

// ==================== k8s 镜像清单（官方常量运行时解析，不写死）====================
// 抓取该精确版本 git tag 的 kubeadm constants.go，解析三个镜像常量；
// 镜像路径按官方 images.go 拼接规则（coredns 自 v1.24 起为双段路径 coredns/coredns，
// v1.25 源码已含该逻辑，此处统一用双段路径）
func k8sImageList(v *Version) ([]ImageEntry, error) {
	tag := strings.TrimPrefix(v.Raw, "v")
	url := fmt.Sprintf("https://raw.githubusercontent.com/kubernetes/kubernetes/v%s/cmd/kubeadm/app/constants/constants.go", tag)
	body, err := httpGet(url, 60*time.Second, 3)
	if err != nil {
		return nil, fmt.Errorf("获取 v%s 官方常量失败（%v）\n备选：在任意机器安装 %s 后执行\n  kubeadm config images list --kubernetes-version=%s", tag, err, v.Raw, v.Raw)
	}
	src := string(body)
	extract := func(name string) (string, error) {
		re := regexp.MustCompile(name + `\s*=\s*"([^"]+)"`)
		if m := re.FindStringSubmatch(src); m != nil {
			return m[1], nil
		}
		return "", fmt.Errorf("常量 %s 未找到", name)
	}
	etcd, err := extract("DefaultEtcdVersion")
	if err != nil {
		return nil, fmt.Errorf("解析官方常量失败: %v", err)
	}
	coredns, err := extract("CoreDNSVersion")
	if err != nil {
		return nil, fmt.Errorf("解析官方常量失败: %v", err)
	}
	pause, err := extract("PauseVersion")
	if err != nil {
		return nil, fmt.Errorf("解析官方常量失败: %v", err)
	}
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已从官方源码解析 v%s 镜像常量：etcd=%s coredns=%s pause=%s", tag, etcd, coredns, pause)))

	return []ImageEntry{
		{"kube-apiserver", "registry.k8s.io/kube-apiserver:" + v.Raw, "API 服务器，控制平面核心入口", true},
		{"kube-controller-manager", "registry.k8s.io/kube-controller-manager:" + v.Raw, "控制器管理器，维护集群期望状态", true},
		{"kube-scheduler", "registry.k8s.io/kube-scheduler:" + v.Raw, "调度器，为 Pod 分配节点", true},
		{"etcd", "registry.k8s.io/etcd:" + etcd, "集群数据存储（控制平面静态 Pod）", true},
		{"coredns", "registry.k8s.io/coredns/coredns:" + coredns, "集群 DNS（路径为双段 coredns/coredns）", true},
		{"kube-proxy", "registry.k8s.io/kube-proxy:" + v.Raw, "每节点 Service 转发（DaemonSet）", false},
		{"pause", "registry.k8s.io/pause:" + pause, "Pod 沙箱母版镜像（containerd 沙箱配置需用同 tag）", false},
	}, nil
}

// ==================== 插件公共工具 ====================
// ghLatestRelease 查询仓库最新 release tag
// 主路径：GitHub API（结构化 json）；兜底：releases/latest 页面 302 重定向解析。
// API 只试 1 次不重试：匿名配额 60 次/小时/IP，超限返回 403，
// 短间隔重试不会解除限流（纯浪费时间），直接走不耗配额的重定向兜底更快
func ghLatestRelease(repo string) (string, error) {
	apiErr := error(nil)
	body, err := httpGet("https://api.github.com/repos/"+repo+"/releases/latest", 20*time.Second, 1)
	if err == nil {
		var data struct {
			TagName string `json:"tag_name"`
		}
		if e := json.Unmarshal(body, &data); e == nil && data.TagName != "" {
			return data.TagName, nil
		}
		err = fmt.Errorf("响应解析失败（tag_name 为空）")
	}
	apiErr = err

	// 兜底：HEAD 请求 releases/latest，GitHub 返回 302 且 Location 带 tag 页地址。
	// 用 ErrUseLastResponse 阻止 client 自动跟随重定向（跟随了就拿不到 Location）
	// 按候选地址依次尝试：gh-proxy 对 releases/latest 只做 301 跳转（Location 不含 /tag/），
	// 解析失败会自动落到官方直连候选，两条路径互为兜底。
	client := &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	rawLatest := "https://github.com/" + repo + "/releases/latest"
	var err2 error
	for _, candidate := range ghProxyCandidates(rawLatest) {
		resp, e := client.Head(candidate)
		if e != nil {
			err2 = e
			continue
		}
		resp.Body.Close()
		// Location 形如 https://github.com/projectcalico/calico/releases/tag/v3.33.1
		loc := resp.Header.Get("Location")
		if i := strings.LastIndex(loc, "/tag/"); i >= 0 {
			tag := strings.TrimPrefix(loc[i+len("/tag/"):], "/")
			if reFull.MatchString(tag) {
				return tag, nil
			}
		}
		err2 = fmt.Errorf("重定向响应未含版本号（Location: %q）", loc)
	}
	return "", fmt.Errorf("GitHub 最新版本查询失败：API（%v）；重定向兜底（%v）。可用环境变量指定版本", apiErr, err2)
}

// 从插件官方部署清单实时提取全部 image 字段（任何版本的镜像命名都以清单为准）。
// 同时兼容普通字段、带前导短横线的列表字段、单/双引号及行尾注释；
// 镜像字段总数与去重后的数量会打印出来，便于核对官方清单是否已完整覆盖。
func manifestImages(url string) ([]string, error) {
	body, err := httpGet(url, 90*time.Second, 3)
	if err != nil {
		return nil, err
	}
	matches := reImageField.FindAllStringSubmatch(string(body), -1)
	seen := map[string]bool{}
	var images []string
	for _, m := range matches {
		img := m[1]
		if !seen[img] {
			seen[img] = true
			images = append(images, img)
		}
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("清单中未提取到任何 image 字段")
	}
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已扫描插件官方清单：%d 个 image 字段，去重后 %d 个镜像（%s）", len(matches), len(images), url)))
	return images, nil
}

func minorOf(ver string) string {
	bare := strings.TrimPrefix(ver, "v")
	parts := strings.Split(bare, ".")
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return bare
}

// ==================== flannel 插件 ====================
type flannelPlugin struct{}

func (flannelPlugin) Name() string { return "flannel" }
func (flannelPlugin) Desc() string {
	return "简单可靠的 L3 网络插件（VXLAN），官方清单要求 k8s >= 1.17"
}

func (flannelPlugin) Resolve(v *Version, arch string) (*PluginResult, error) {
	ver := os.Getenv("FLANNEL_VERSION")
	if ver == "" {
		t, err := ghLatestRelease("flannel-io/flannel")
		if err != nil {
			return nil, fmt.Errorf("flannel 最新版本查询失败（GitHub API: %v），可用环境变量 FLANNEL_VERSION=vX.Y.Z 指定", err)
		}
		ver = t
	}
	manifestURL := fmt.Sprintf("https://github.com/flannel-io/flannel/releases/download/%s/kube-flannel.yml", ver)
	images, err := manifestImages(manifestURL)
	if err != nil {
		return nil, fmt.Errorf("flannel 镜像清单提取失败（%s）: %v", manifestURL, err)
	}
	res := &PluginResult{
		Name: "flannel", Version: ver, ManifestURL: manifestURL,
		Note: fmt.Sprintf("flannel 官方未发布逐版本兼容矩阵，官方清单要求 k8s >= 1.17（当前 %s 满足）", v.Raw),
	}
	for _, img := range images {
		usage := "flannel 组件（每节点 DaemonSet/initContainer）"
		switch {
		case strings.Contains(img, "cni-plugin"):
			usage = "initContainer 安装 CNI 二进制（tag 与主版本不同，已按官方清单实时提取）"
		case strings.HasSuffix(img, "/flannel:"+ver) || strings.Contains(img, "/flannel:"):
			usage = "flannel 主镜像（每节点 DaemonSet）"
		}
		res.Images = append(res.Images, ImageEntry{"flannel", img, usage, false})
	}
	res.Files = []FileEntry{{
		Desc:    "flannel 网络插件部署清单（kubectl apply 部署插件用）",
		URL:     manifestURL,
		ApplyOn: "master",
	}}
	return res, nil
}

// ==================== calico 插件 ====================
type calicoPlugin struct{}

func (calicoPlugin) Name() string { return "calico" }
func (calicoPlugin) Desc() string { return "BGP/VXLAN 网络 + NetworkPolicy（镜像在 quay.io）" }

func (calicoPlugin) Resolve(v *Version, arch string) (*PluginResult, error) {
	ver := os.Getenv("CALICO_VERSION")
	if ver == "" {
		t, err := ghLatestRelease("projectcalico/calico")
		if err != nil {
			return nil, fmt.Errorf("calico 最新版本查询失败（GitHub API: %v），可用环境变量 CALICO_VERSION=vX.Y.Z 指定", err)
		}
		ver = t
	}
	res := &PluginResult{
		Name: "calico", Version: ver,
		ManifestURL: fmt.Sprintf("https://raw.githubusercontent.com/projectcalico/calico/%s/manifests/calico.yaml", ver),
	}

	// 兼容性：从官方 requirements 页实时解析实测 k8s 版本列表
	cm := minorOf(ver)
	res.Note = calicoCompatNote(cm, v)

	// 镜像：官方 calico.yaml 实时提取，VXLAN 清单兜底
	images, err := manifestImages(res.ManifestURL)
	if err != nil {
		alt := fmt.Sprintf("https://raw.githubusercontent.com/projectcalico/calico/%s/manifests/calico-vxlan.yaml", ver)
		if imgs2, err2 := manifestImages(alt); err2 == nil {
			images = imgs2
			res.ManifestURL = alt
		} else {
			return nil, fmt.Errorf("calico 镜像清单提取失败: %v", err)
		}
	}
	for _, img := range images {
		usage := "calico 组件（每节点 DaemonSet/initContainer/Deployment）"
		switch {
		case strings.Contains(img, "/node:"):
			usage = "每节点代理（DaemonSet），BGP/VXLAN 数据面"
		case strings.Contains(img, "/calico:"):
			usage = "多功能镜像（install-cni / kube-controllers / upgrade-ipam 共用）"
		case strings.Contains(img, "third-party-cni-plugins"):
			usage = "上游 CNI 插件（portmap/host-local 等）"
		}
		res.Images = append(res.Images, ImageEntry{"calico", img, usage, false})
	}
	res.Files = []FileEntry{{
		Desc:    "calico 网络插件部署清单（kubectl apply 部署插件用）",
		URL:     res.ManifestURL,
		ApplyOn: "master",
	}}
	return res, nil
}

// calicoCompatNote 解析官方 requirements 页 "We test Calico vX against ..." 段落
func calicoCompatNote(calicoMinor string, v *Version) string {
	url := fmt.Sprintf("https://docs.tigera.io/calico/%s/getting-started/kubernetes/requirements", calicoMinor)
	body, err := httpGet(url, 60*time.Second, 2)
	if err != nil {
		return fmt.Sprintf("calico %s.x 兼容矩阵查询失败（%v），请人工查官方 requirements 页确认", calicoMinor, err)
	}
	page := string(body)
	idx := strings.Index(page, "test Calico")
	if idx < 0 {
		return fmt.Sprintf("calico %s.x 官方页面未解析出兼容矩阵，请人工查：%s", calicoMinor, url)
	}
	segment := page[idx:]
	if end := strings.Index(segment, "CNI plug-in"); end > 0 {
		segment = segment[:end]
	}
	re := regexp.MustCompile(`1\.(\d+)`)
	seen := map[int]bool{}
	var tested []string
	for _, m := range re.FindAllStringSubmatch(segment, -1) {
		n := atoi(m[1])
		if n >= minSupportedMinor && n <= maintainedMaxMinor+3 && !seen[n] { // 过滤正文里无关的 1.x 引用
			seen[n] = true
			tested = append(tested, fmt.Sprintf("1.%d", n))
		}
	}
	if len(tested) == 0 {
		return fmt.Sprintf("calico %s.x 官方页面未解析出兼容矩阵，请人工查：%s", calicoMinor, url)
	}
	list := strings.Join(tested, "、")
	for _, t := range tested {
		if t == fmt.Sprintf("1.%d", v.Minor) {
			return fmt.Sprintf("calico %s.x 官方实测支持 k8s %s，当前 %s 在列", calicoMinor, list, v.Raw)
		}
	}
	return fmt.Sprintf("兼容性警告：calico %s.x 官方实测的 k8s 版本为 %s，不含当前 %s（表外版本可能能用但官方不主动测试，生产环境不建议）", calicoMinor, list, v.Raw)
}

// ==================== 交互输入（带重试）====================
func promptLine(r *bufio.Reader, label string) string {
	fmt.Print(label)
	line, err := r.ReadString('\n')
	if err != nil && line == "" { // EOF / Ctrl-D
		fmt.Fprintln(os.Stderr, cErr(cRed, "\n输入结束，退出。"))
		os.Exit(1)
	}
	return strings.TrimSpace(line)
}

func confirmAction(r *bufio.Reader, label string) bool {
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, label+" [y/N]: "))
		switch in {
		case "y", "yes":
			return true
		case "", "n", "no":
			return false
		}
		if attempt < maxRetries {
			fmt.Fprintln(os.Stderr, cErr(cYel, "请输入 y 或 n"))
		}
	}
	return false
}

// confirmOverwriteExisting 在真正下载前确认同名产物，默认保留，避免静默覆盖。
func confirmOverwriteExisting(r *bufio.Reader, label string, paths ...string) (bool, error) {
	var existing []string
	for _, path := range paths {
		_, err := os.Lstat(path)
		switch {
		case err == nil:
			existing = append(existing, path)
		case os.IsNotExist(err):
			continue
		default:
			return false, fmt.Errorf("检查%s %s 失败：%v", label, path, err)
		}
	}
	if len(existing) == 0 {
		return true, nil
	}
	fmt.Printf("\n检测到同名%s：\n", label)
	for _, path := range existing {
		fmt.Printf("  - %s\n", path)
	}
	if !confirmAction(r, "是否覆盖以上"+label+"（将重新下载并替换）") {
		fmt.Printf("已保留现有%s，未开始下载。\n", label)
		return false, nil
	}
	return true, nil
}

// chooseAction 选择本次操作；回车默认生成新清单。
func chooseAction(r *bufio.Reader) int {
	fmt.Println(cOut(cBold, "请选择操作："))
	fmt.Printf("  %s 新获取资源（清单 + 安装包 + 镜像 + 整合包，一次完成）\n", cOut(cGreen, "1."))
	fmt.Printf("  %s 检测并下载镜像（单独补下载时使用）\n", cOut(cGreen, "2."))
	fmt.Printf("  %s 下载离线安装包（单独补下载时使用）\n", cOut(cGreen, "3."))
	fmt.Printf("  %s 退出（也可输入 q）\n", cOut(cGreen, "0."))
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, "请输入序号（回车默认 1）: "))
		switch in {
		case "", "1":
			return 1
		case "2":
			return 2
		case "3":
			return 3
		case "0", "q", "quit", "exit":
			return 0
		}
		if attempt < maxRetries {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("输入无效，请选择 1、2、3，或输入 0/q 退出（还可重试 %d 次）", maxRetries-attempt)))
		}
	}
	fmt.Fprintln(os.Stderr, cErr(cRed, "错误：操作选择连续失败，退出。"))
	os.Exit(1)
	return 0
}

func isBackInput(in string) bool {
	in = strings.ToLower(strings.TrimSpace(in))
	return in == "b" || in == "back" || in == "返回"
}

// chooseArch 选择架构：arm/amd（兼容 arm64/amd64/aarch64/x86_64 写法），支持返回主菜单。
func chooseArch(r *bufio.Reader) (string, error) {
	valid := map[string]string{
		"arm": "arm64", "arm64": "arm64", "aarch64": "arm64", "1": "arm64",
		"amd": "amd64", "amd64": "amd64", "x86_64": "amd64", "x86": "amd64", "2": "amd64",
	}
	label := "请选择目标机器架构 [arm/amd]（1=arm64, 2=amd64，b=返回主菜单，回车默认 amd64）: "
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, label))
		if isBackInput(in) {
			return "", errNavigateBack
		}
		if in == "" {
			in = "amd"
		}
		if arch, ok := valid[in]; ok {
			return arch, nil
		}
		if attempt < maxRetries {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("输入无效（架构只支持 arm/amd），请重新输入（还可重试 %d 次）", maxRetries-attempt)))
		}
	}
	return "", fmt.Errorf("架构选择连续失败")
}

func latestStableKubernetesVersionFromURL(rawURL string) (string, error) {
	body, err := httpGet(rawURL, 20*time.Second, 3)
	if err != nil {
		return "", fmt.Errorf("查询 Kubernetes 最新稳定版失败：%v", err)
	}
	latest := strings.TrimSpace(string(body))
	if !reFull.MatchString(latest) {
		return "", fmt.Errorf("Kubernetes 最新稳定版响应无效：%q", latest)
	}
	if !strings.HasPrefix(latest, "v") {
		latest = "v" + latest
	}
	return latest, nil
}

func latestStableKubernetesVersion() (string, error) {
	return latestStableKubernetesVersionFromURL("https://dl.k8s.io/release/stable.txt")
}

// inputVersion 默认使用官方最新稳定版；输入 b 返回架构选择。
func inputVersion(r *bufio.Reader, arch string) (*Version, error) {
	latest, err := latestStableKubernetesVersion()
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(os.Stderr, ">>> Kubernetes 官方最新稳定版：%s\n", latest)
	label := fmt.Sprintf("请输入 Kubernetes 版本（回车默认最新版 %s；也可输入 1.37 解析最新补丁，b=返回上一步）: ", latest)
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := promptLine(r, label)
		if isBackInput(in) {
			return nil, errNavigateBack
		}
		if in == "" {
			in = latest
		}
		v, err := parseVersion(in, arch)
		if err == nil {
			return v, nil
		}
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("版本校验失败：%v", err)))
		if attempt < maxRetries {
			fmt.Fprintf(os.Stderr, "%s\n\n", cErr(cYel, fmt.Sprintf("请重新输入（还可重试 %d 次）", maxRetries-attempt)))
		}
	}
	return nil, fmt.Errorf("版本输入连续失败")
}

// chooseKubeProxyMode 在向导中让用户确认 kube-proxy 模式：
// 先展示该 Kubernetes 版本的自动推荐（v1.33+ nftables GA → nftables，
// 更早版本 iptables），用户可直接回车采纳推荐，或显式改选 iptables
// （v1.31+ 官方同样支持，兼容旧习惯/特殊环境）。返回空串表示未选择，
// 后续按自动推荐执行。
func chooseKubeProxyMode(r *bufio.Reader, v *Version) (string, error) {
	advMode, advReason, _ := kubeProxyPolicy(v)
	fmt.Fprintf(os.Stderr, ">>> K8s %s 的 kube-proxy 自动推荐模式：%s\n", v.Raw, cOut(cGreen, advMode))
	fmt.Fprintf(os.Stderr, "    依据：%s\n", cOut(cGray, advReason))
	options := []string{advMode}
	other := "iptables"
	if advMode == "iptables" {
		other = "nftables"
	}
	// 自动推荐 nftables 时，iptables 作为第 2 选项（兼容选择，官方支持）；
	// 自动推荐 iptables（老版本）时不提供 nftables 选项（不可用/不稳）。
	if advMode == "nftables" {
		options = append(options, "iptables")
	}
	otherNote := ""
	if other == "iptables" {
		otherNote = "（兼容模式，官方同样支持；适合习惯 iptables 或特殊网络环境）"
	}
	fmt.Println(cOut(cBold, "请选择 kube-proxy 模式（回车采纳推荐）："))
	for i, m := range options {
		tag := "（推荐）"
		if i > 0 {
			tag = otherNote
		}
		fmt.Printf("  %s %s%s\n", cOut(cGreen, fmt.Sprintf("%d.", i+1)), cOut(cCyan, m), tag)
	}
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, fmt.Sprintf("请输入序号或模式名（回车默认 %s，b=返回版本选择）: ", advMode)))
		if isBackInput(in) {
			return "", errNavigateBack
		}
		if in == "" {
			return advMode, nil
		}
		for i, m := range options {
			if in == m || in == fmt.Sprintf("%d", i+1) {
				return m, nil
			}
		}
		if attempt < maxRetries {
			fmt.Fprintln(os.Stderr, cErr(cYel, "输入无效，请选择列表中的模式"))
		}
	}
	return "", fmt.Errorf("kube-proxy 模式选择连续失败")
}

// choosePlugin 插件选择：注册表动态生成选项，回车默认第一个，输入 b 返回版本选择。
func choosePlugin(r *bufio.Reader) (Plugin, error) {
	fmt.Printf("%s\n", cOut(cBold, "请选择网络插件："))
	for i, p := range pluginRegistry {
		fmt.Printf("  %s %-8s %s\n", cOut(cGreen, fmt.Sprintf("%d.", i+1)), cOut(cCyan, p.Name()), p.Desc())
	}
	label := fmt.Sprintf("输入插件名或序号（回车默认 %s，b=返回上一步）: ", pluginRegistry[0].Name())
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, label))
		if isBackInput(in) {
			return nil, errNavigateBack
		}
		if in == "" {
			return pluginRegistry[0], nil
		}
		for i, p := range pluginRegistry {
			if in == p.Name() || in == fmt.Sprintf("%d", i+1) {
				return p, nil
			}
		}
		names := make([]string, len(pluginRegistry))
		for i, p := range pluginRegistry {
			names[i] = p.Name()
		}
		if attempt < maxRetries {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("插件不支持：%s（当前支持：%s），请重新输入（还可重试 %d 次）", in, strings.Join(names, "/"), maxRetries-attempt)))
		}
	}
	return nil, fmt.Errorf("插件选择连续失败")
}

// ==================== Ansible 完全离线安装包 ====================
// 安装包与镜像包分开生成：前者含 containerd/runc/CNI/nerdctl、插件 YAML、
// Kubernetes 三件套、chrony/bash-completion、按版本选择的代理工具、节点 RPM/DEB
// 依赖，以及独立目录中的控制机 Ansible/Python 依赖；后者含镜像 tar。
func packageTargetByID(id string) (PackageTarget, bool) {
	for _, target := range packageTargetRegistry {
		if target.ID == id {
			return target, true
		}
	}
	return PackageTarget{}, false
}

func packageTargetsForGroup(group packageTargetGroup) ([]PackageTarget, error) {
	targets := make([]PackageTarget, 0, len(group.TargetIDs))
	for _, id := range group.TargetIDs {
		target, ok := packageTargetByID(id)
		if !ok {
			return nil, fmt.Errorf("操作系统分组 %s 引用了未注册目标 %s", group.ID, id)
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func preferredPackageTarget(preferred string) PackageTarget {
	if target, ok := packageTargetByID(preferred); ok {
		return target
	}
	return packageTargetRegistry[0]
}

func choosePackageTargetGroup(r *bufio.Reader, preferred PackageTarget, roles ...string) (packageTargetGroup, error) {
	role := "客户 master/node"
	if len(roles) > 0 && strings.TrimSpace(roles[0]) != "" {
		role = roles[0]
	}
	defaultGroup := packageTargetGroups[0]
	for _, group := range packageTargetGroups {
		for _, id := range group.TargetIDs {
			if id == preferred.ID {
				defaultGroup = group
			}
		}
	}
	fmt.Println(cOut(cBold, "请选择 "+role+" 的操作系统类型："))
	for i, group := range packageTargetGroups {
		marker := ""
		if group.ID == defaultGroup.ID {
			marker = "（默认）"
		}
		fmt.Printf("  %s %s%s\n", cOut(cGreen, fmt.Sprintf("%d.", i+1)), group.Name, marker)
	}
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, fmt.Sprintf("请输入序号（回车默认 %s，b=返回主菜单）: ", defaultGroup.Name)))
		if isBackInput(in) {
			return packageTargetGroup{}, errNavigateBack
		}
		if in == "" {
			return defaultGroup, nil
		}
		for i, group := range packageTargetGroups {
			if in == group.ID || in == fmt.Sprintf("%d", i+1) {
				return group, nil
			}
		}
		if attempt < maxRetries {
			fmt.Fprintln(os.Stderr, cErr(cYel, "输入无效，请选择操作系统类型"))
		}
	}
	return packageTargetGroup{}, fmt.Errorf("操作系统类型选择连续失败")
}

func choosePackageTargetVersion(r *bufio.Reader, group packageTargetGroup, preferred PackageTarget) (PackageTarget, error) {
	targets, err := packageTargetsForGroup(group)
	if err != nil {
		return PackageTarget{}, err
	}
	defaultTarget := targets[0]
	for _, target := range targets {
		if target.ID == preferred.ID {
			defaultTarget = target
		}
	}
	fmt.Println(cOut(cBold, "请选择具体系统版本（包名相同，版本用于匹配依赖和收集环境）:"))
	for i, target := range targets {
		marker := ""
		if target.ID == defaultTarget.ID {
			marker = "（默认）"
		}
		fmt.Printf("  %s %s%s\n", cOut(cGreen, fmt.Sprintf("%d.", i+1)), target.Name, marker)
	}
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, fmt.Sprintf("请输入序号（回车默认 %s，b=返回系统类型）: ", defaultTarget.ID)))
		if isBackInput(in) {
			return PackageTarget{}, errNavigateBack
		}
		if in == "" {
			return defaultTarget, nil
		}
		for i, target := range targets {
			if in == target.ID || in == fmt.Sprintf("%d", i+1) {
				return target, nil
			}
		}
		if attempt < maxRetries {
			fmt.Fprintln(os.Stderr, cErr(cYel, "输入无效，请选择具体系统版本"))
		}
	}
	return PackageTarget{}, fmt.Errorf("操作系统版本选择连续失败")
}

func choosePackageTarget(r *bufio.Reader, preferred string) (PackageTarget, error) {
	return choosePackageTargetForRole(r, preferred, "客户 master/node", "OFFLINE_OS_IMAGE")
}

func choosePackageTargetForRole(r *bufio.Reader, preferred, role, imageEnv string) (PackageTarget, error) {
	preferredTarget := preferredPackageTarget(preferred)
	for {
		group, err := choosePackageTargetGroup(r, preferredTarget, role)
		if err != nil {
			return PackageTarget{}, err
		}
		target, err := choosePackageTargetVersion(r, group, preferredTarget)
		if err == errNavigateBack {
			continue
		}
		if err != nil {
			return PackageTarget{}, err
		}
		return packageTargetWithImageOverrideEnv(target, imageEnv)
	}
}

// OFFLINE_OS_IMAGE 可覆盖收集容器，例如麒麟其他 SP 或客户内部兼容镜像。
// 覆盖只改变收集环境，不改变所选目标的 RPM/DEB 类型。
func packageTargetWithImageOverride(target PackageTarget) (PackageTarget, error) {
	return packageTargetWithImageOverrideEnv(target, "OFFLINE_OS_IMAGE")
}

func packageTargetWithImageOverrideEnv(target PackageTarget, envName string) (PackageTarget, error) {
	image := strings.TrimSpace(os.Getenv(envName))
	if image != "" {
		if strings.ContainsAny(image, " \t\r\n") {
			return PackageTarget{}, fmt.Errorf("%s 不能包含空白字符", envName)
		}
		target.Image = image
	}
	return target, nil
}

func pluginResultFromState(state *GenerationState) (*PluginResult, error) {
	if state == nil || state.Plugin == "" || state.PluginVersion == "" {
		return nil, fmt.Errorf("上次状态缺少插件信息")
	}
	manifestURL := state.PluginManifest
	if manifestURL == "" {
		switch state.Plugin {
		case "flannel":
			manifestURL = fmt.Sprintf("https://github.com/flannel-io/flannel/releases/download/%s/kube-flannel.yml", state.PluginVersion)
		case "calico":
			manifestURL = fmt.Sprintf("https://raw.githubusercontent.com/projectcalico/calico/%s/manifests/calico.yaml", state.PluginVersion)
		default:
			return nil, fmt.Errorf("上次状态中的插件 %s 不受支持", state.Plugin)
		}
	}
	return &PluginResult{
		Name: state.Plugin, Version: state.PluginVersion, ManifestURL: manifestURL,
		Files: []FileEntry{{
			Desc: state.Plugin + " 网络插件部署清单（master 上 kubectl apply）",
			URL:  manifestURL, ApplyOn: "master",
		}},
	}, nil
}

func packageComponentVersion(envName, fallback string, keepV bool) (string, error) {
	value := strings.TrimSpace(os.Getenv(envName))
	if value == "" {
		value = fallback
	}
	if keepV {
		value = "v" + strings.TrimPrefix(value, "v")
	} else {
		value = strings.TrimPrefix(value, "v")
	}
	if !regexp.MustCompile(`^v?[0-9][0-9A-Za-z.+_-]*$`).MatchString(value) {
		return "", fmt.Errorf("%s 版本格式不正确：%s", envName, value)
	}
	return value, nil
}

// ==================== 组件版本与 K8s 兼容性校验 ====================
// 依据（2026-12 核实）：
//   - containerd 官方 RELEASES.md Kubernetes Support 矩阵：
//     K8s 1.32→2.0.1+，1.33→2.0.4+，1.34→2.0.6+，1.35→2.1.5+，1.36→2.2.0+，
//     1.37→2.4.0+ 或 2.3.0+；
//   - SIG Node 决议：containerd v1.y 的最后支持版本是 K8s v1.35，v1.36.0 起移除支持；
//   - containerd 2.0 移除 CRI v1alpha2，K8s 1.25 起 kubelet 只使用 CRI v1，
//     因此 containerd 2.x 不能配 K8s ≤ 1.24（硬性不兼容，非推荐问题）。
// 校验失败即报错退出，不静默放行——离线包一旦打错，交付后无在线修复机会。

// containerdMinorSupport 返回该 K8s 小版本对应的 containerd 最低推荐版本与说明。
// minor 为 K8s Minor（如 38）。返回空串表示该 K8s 版本没有官方矩阵条目（越界）。
func containerdMinorSupport(minor int) (minVersion, note string) {
	switch {
	case minor < 25:
		return "", "K8s 1.24 及更早版本已超出本工具支持范围（kubelet CRI v1 边界），请选择 v1.25+"
	case minor <= 31:
		// 官方矩阵未覆盖 1.25-1.31 的最低线，硬边界只有 CRI v1（containerd 1.6.15+）；
		// 1.7.24+ 为矩阵中 1.32/1.33 的可选项，作为此区间的稳妥推荐。
		return "1.6.15", "K8s 1.25-1.31 官方矩阵未列最低线；CRI v1 要求 containerd 1.6.15+，建议 1.7.24+ 或 2.0+"
	case minor == 32:
		return "2.0.1", "官方矩阵：K8s 1.32 → containerd 2.0.1+"
	case minor == 33:
		return "2.0.4", "官方矩阵：K8s 1.33 → containerd 2.0.4+"
	case minor == 34:
		return "2.0.6", "官方矩阵：K8s 1.34 → containerd 2.0.6+"
	case minor == 35:
		return "2.1.5", "官方矩阵：K8s 1.35 → containerd 2.1.5+（containerd v1.y 的最后支持版本）"
	case minor == 36:
		return "2.2.0", "官方矩阵：K8s 1.36 → containerd 2.2.0+（v1.36.0 起移除 containerd v1.y 支持）"
	default: // 37 及以后
		return "2.3.0", "官方矩阵：K8s 1.37+ → containerd 2.3.0+/2.4.0+"
	}
}

// versionAtLeast 比较点分数字版本 a >= b（忽略 v 前缀，段数不同按 0 补齐）。
// 非数字段（如 "2.0.0-rc.1" 的 rc）按 0 处理，只做粗粒度判断。
func versionAtLeast(a, b string) bool {
	parse := func(s string) []int {
		s = strings.TrimPrefix(strings.TrimSpace(s), "v")
		parts := strings.SplitN(s, ".", 4)
		nums := make([]int, len(parts))
		for i, p := range parts {
			n := 0
			fmt.Sscanf(p, "%d", &n)
			nums[i] = n
		}
		return nums
	}
	pa, pb := parse(a), parse(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		av, bv := 0, 0
		if i < len(pa) {
			av = pa[i]
		}
		if i < len(pb) {
			bv = pb[i]
		}
		if av != bv {
			return av > bv
		}
	}
	return true
}

// validateComponentVersions 校验组件版本与 K8s 版本的兼容性。
// 校验项：containerd（官方矩阵 + CRI 硬边界）。runc/CNI/nerdctl 跟随
// containerd 生态发布，无独立 K8s 矩阵，只做存在性校验（packageComponentVersion
// 已完成格式校验）。返回兼容性说明供 plan 打印展示。
func validateComponentVersions(v *Version, containerdVersion string) (string, error) {
	minVersion, note := containerdMinorSupport(v.Minor)
	if minVersion == "" {
		return "", fmt.Errorf("%s", note)
	}
	major := 0
	if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(containerdVersion, "v")), "2.") {
		major = 2
	}
	// 硬边界：containerd 2.x（无 CRI v1alpha2）不能配 K8s ≤ 1.24
	if major == 2 && v.Minor < 25 {
		return "", fmt.Errorf("containerd %s 不兼容 K8s %s：containerd 2.0 起移除 CRI v1alpha2，而 K8s 1.24 及更早的 kubelet 依赖它；请降级 containerd 1.7 系列或升级 K8s", containerdVersion, v.Raw)
	}
	// 边界：containerd 1.x 不能配 K8s 1.36+（SIG Node 决议移除支持）
	if major == 0 || major == 1 {
		if v.Minor >= 36 {
			return "", fmt.Errorf("containerd %s 不兼容 K8s %s：v1.36.0 起 kubelet 移除 containerd v1.y 支持（v1.35 为最后支持版本）；请使用 containerd 2.3.0+", containerdVersion, v.Raw)
		}
		if !versionAtLeast(containerdVersion, "1.6.15") {
			return "", fmt.Errorf("containerd %s 过旧：K8s 1.25+ 要求 CRI v1，最低 containerd 1.6.15", containerdVersion)
		}
	}
	if !versionAtLeast(containerdVersion, minVersion) {
		return "", fmt.Errorf("containerd %s 低于 K8s %s 的官方推荐最低版本 %s（%s）；请设置 CONTAINERD_VERSION 环境变量或升级 K8s", containerdVersion, v.Raw, minVersion, note)
	}
	return fmt.Sprintf("containerd %s 满足 K8s %s 官方兼容要求（%s）", containerdVersion, v.Raw, note), nil
}

// state 携带用户在向导中选择的 kube-proxy 模式（KubeProxyMode，可为 nil 或空）：
// 空 = 按版本自动推荐；非空 = 按用户选择生成（RPM 系统包、kube-proxy-config.yaml
// 随之切换），保证离线包内容与用户在终端看到并确认的模式一致。
func buildOfflinePackagePlan(v *Version, arch string, plugin *PluginResult, target PackageTarget, state *GenerationState) (*OfflinePackagePlan, error) {
	if v == nil || plugin == nil || len(plugin.Files) == 0 {
		return nil, fmt.Errorf("缺少 Kubernetes 版本或网络插件清单，无法生成安装包计划")
	}
	if arch != "amd64" && arch != "arm64" {
		return nil, fmt.Errorf("安装包架构只支持 amd64/arm64，收到：%s", arch)
	}
	if target.Family != "rpm" && target.Family != "deb" {
		return nil, fmt.Errorf("未知安装包类型：%s", target.Family)
	}
	proxyMode, proxyReason, proxyPackage, err := resolveKubeProxyPolicyState(state, v)
	if err != nil {
		return nil, err
	}
	containerdVersion, err := packageComponentVersion("CONTAINERD_VERSION", "2.4.1", false)
	if err != nil {
		return nil, err
	}
	// 组件版本与 K8s 版本兼容性硬校验（containerd 官方矩阵 + CRI 边界）：
	// 不匹配直接报错，不让离线包带病生成——交付后无在线修复机会
	compatNote, err := validateComponentVersions(v, containerdVersion)
	if err != nil {
		return nil, err
	}
	runcVersion, err := packageComponentVersion("RUNC_VERSION", "1.5.2", false)
	if err != nil {
		return nil, err
	}
	cniVersion, err := packageComponentVersion("CNI_VERSION", "v1.9.1", true)
	if err != nil {
		return nil, err
	}
	nerdctlVersion, err := packageComponentVersion("NERDCTL_VERSION", "2.4.1", false)
	if err != nil {
		return nil, err
	}
	plan := &OfflinePackagePlan{
		KubernetesVersion: v.Raw, Arch: arch, Target: target.ID, TargetName: target.Name,
		PackageFamily: target.Family, CollectorImage: target.Image,
		KubeProxyMode: proxyMode, KubeProxyModeReason: proxyReason, KubeProxySystemPackage: proxyPackage,
		KubeadmConfigAPIVersion: kubeadmConfigAPIVersion(v),
		ContainerdVersion:       containerdVersion, RuncVersion: runcVersion,
		CNIVersion: cniVersion, NerdctlVersion: nerdctlVersion,
		ComponentCompatNote: compatNote,
		Plugin:              plugin.Name, PluginVersion: plugin.Version,
	}
	plan.Resources = []PackageResource{
		{Path: fmt.Sprintf("containerd-%s-linux-%s.tar.gz", containerdVersion, arch), URL: fmt.Sprintf("https://github.com/containerd/containerd/releases/download/v%s/containerd-%s-linux-%s.tar.gz", containerdVersion, containerdVersion, arch), Description: "containerd 容器运行时"},
		{Path: "runc." + arch, URL: fmt.Sprintf("https://github.com/opencontainers/runc/releases/download/v%s/runc.%s", runcVersion, arch), Description: "runc OCI 运行时"},
		{Path: fmt.Sprintf("cni-plugins-linux-%s-%s.tgz", arch, cniVersion), URL: fmt.Sprintf("https://github.com/containernetworking/plugins/releases/download/%s/cni-plugins-linux-%s-%s.tgz", cniVersion, arch, cniVersion), Description: "CNI 网络插件二进制"},
		{Path: "containerd.service", URL: fmt.Sprintf("https://raw.githubusercontent.com/containerd/containerd/v%s/containerd.service", containerdVersion), Description: "containerd systemd 服务"},
		{Path: fmt.Sprintf("nerdctl-full-%s-linux-%s.tar.gz", nerdctlVersion, arch), URL: fmt.Sprintf("https://github.com/containerd/nerdctl/releases/download/v%s/nerdctl-full-%s-linux-%s.tar.gz", nerdctlVersion, nerdctlVersion, arch), Description: "nerdctl 完整工具包"},
	}
	for _, file := range plugin.Files {
		parsed, err := url.Parse(file.URL)
		if err != nil || filepath.Base(parsed.Path) == "." || filepath.Base(parsed.Path) == "/" {
			return nil, fmt.Errorf("插件清单地址无法提取文件名：%s", file.URL)
		}
		plan.Resources = append(plan.Resources, PackageResource{Path: filepath.Base(parsed.Path), URL: file.URL, Description: file.Desc})
	}
	if target.Family == "rpm" {
		plan.Resources = append(plan.Resources, PackageResource{
			Path:        "rpms/repomd.xml.key",
			URL:         fmt.Sprintf("https://pkgs.k8s.io/core:/stable:/v%s/rpm/repodata/repomd.xml.key", minorOf(v.Raw)),
			Description: "Kubernetes RPM 仓库 GPG 公钥",
		})
	} else {
		plan.Resources = append(plan.Resources, PackageResource{
			Path:        "debs/kubernetes-release.key",
			URL:         fmt.Sprintf("https://pkgs.k8s.io/core:/stable:/v%s/deb/Release.key", minorOf(v.Raw)),
			Description: "Kubernetes DEB 仓库公钥（留作审计，离线本地安装不依赖在线仓库）",
		})
	}
	return plan, nil
}

func printOfflinePackagePlan(plan *OfflinePackagePlan) {
	printGroupHeader("── Ansible 完全离线安装包计划 ─────────────────────────")
	fmt.Printf("  目标系统：%s\n", cOut(cCyan, plan.TargetName))
	fmt.Printf("  节点收集镜像：%s（容器随本机架构运行，目标包架构 %s）\n", cOut(cCyan, plan.CollectorImage), plan.Arch)
	fmt.Printf("  kube-proxy：%s（节点系统包：%s）\n", cOut(cGreen, plan.KubeProxyMode), plan.KubeProxySystemPackage)
	fmt.Printf("  选择依据：%s\n", cOut(cGray, plan.KubeProxyModeReason))
	if plan.KubeProxyMode == "nftables" {
		fmt.Printf("  %s\n", cErr(cYel, "运行要求：所有节点 Linux 内核 >= 5.13，nft >= 1.0.1；旧内核发行版需先确认兼容性"))
	}
	fmt.Printf("  组件版本：containerd=%s，runc=%s，CNI=%s，nerdctl=%s\n",
		plan.ContainerdVersion, plan.RuncVersion, plan.CNIVersion, plan.NerdctlVersion)
	if plan.ComponentCompatNote != "" {
		fmt.Printf("  兼容性校验：%s\n", cOut(cGreen, plan.ComponentCompatNote))
	}
	for _, resource := range plan.Resources {
		fmt.Printf("    %s：%s\n", cOut(cBlue, resource.Path), cOut(cGray, resource.Description))
	}
	if plan.PackageFamily == "rpm" {
		fmt.Printf("    %s\n", cOut(cBlue, fmt.Sprintf("rpms/*.rpm：kubeadm/kubelet/kubectl、kubernetes-cni、cri-tools、chrony、bash-completion、%s 及全部解析依赖", plan.KubeProxySystemPackage)))
	} else {
		fmt.Printf("    %s\n", cOut(cBlue, fmt.Sprintf("debs/*.deb：kubeadm/kubelet/kubectl、kubernetes-cni、cri-tools、chrony、bash-completion、%s 及全部解析依赖", plan.KubeProxySystemPackage)))
	}
}

// stallWatchdog 包装 resp.Body：一旦 readStall 秒内无新数据即主动中断读取。
// 配合 http.Client{Timeout: 0}（无总超时）实现「慢可以，停死不行」——
// 慢速代理（实测 ~10KB/s）下大文件总时长不可预估，总超时必然误杀。
//
// 关键实现点：timer 触发时必须 Close 底层 body——只 close 标记 channel
// 无法中断已经阻塞在 body.Read() 里的 goroutine（旧版正是这个 bug，
// 停滞检测形同虚设，代理挂死后进程永久卡死）。http response body
// 被 Close 后，阻塞中的 Read 会立即返回错误；Close 幂等，多次调用安全。
type stallWatchdog struct {
	body     io.ReadCloser
	interval time.Duration
	stall    time.Duration
	timer    *time.Timer
	stopped  chan struct{}
}

func newStallWatchdog(body io.ReadCloser, readStall time.Duration) *stallWatchdog {
	w := &stallWatchdog{body: body, interval: 500 * time.Millisecond, stall: readStall, stopped: make(chan struct{})}
	w.timer = time.AfterFunc(w.stall, func() {
		close(w.stopped)
		body.Close() // 真中断：让阻塞中的 Read 立即返回错误
	})
	return w
}

func (w *stallWatchdog) Read(p []byte) (int, error) {
	if w.timer != nil {
		w.timer.Reset(w.stall)
	}
	return w.body.Read(p)
}

func (w *stallWatchdog) Close() error {
	if w.timer != nil {
		w.timer.Stop()
	}
	select {
	case <-w.stopped:
	default:
	}
	return w.body.Close()
}

func (w *stallWatchdog) stalled() bool {
	select {
	case <-w.stopped:
		return true
	default:
		return false
	}
}

// ==================== 下载进度显示 ====================

// downloadStallTimeout 连续无数据判定停滞的阈值。
// 正常下载（即使慢速）数据是持续到达的，60 秒一个字节没来基本就是代理挂死。
const downloadStallTimeout = 60 * time.Second

// progressCounter 是 io.Writer 包装：只计数不做事，配合 io.MultiWriter 用。
type progressCounter struct{ n int64 }

func (c *progressCounter) Write(p []byte) (int, error) {
	atomic.AddInt64(&c.n, int64(len(p)))
	return len(p), nil
}

// humanSize 字节数人性化（B/KB/MB/GB）
func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%dB", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f%cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// startProgressReporter 启动后台进度打印：每 2 秒用 \r 刷新同一行，
// 显示「已下载/总量（百分比，速度）」；总量未知时只显示已下载和速度。
// 停滞时速度显示 0B/s，一眼可辨。返回停止函数（下载结束必须调用）。
// base=续传起点字节数；total=文件总大小（<0 表示未知）。
func startProgressReporter(counter *progressCounter, base, total int64) (stop func()) {
	done := make(chan struct{})
	printed := &atomic.Bool{}
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		prev := base
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				cur := base + atomic.LoadInt64(&counter.n)
				speed := float64(cur-prev) / 2
				prev = cur
				printed.Store(true)
				if total > 0 {
					pct := float64(cur) / float64(total) * 100
					if pct > 100 {
						pct = 100
					}
					fmt.Printf("\r    下载中 %s / %s（%.1f%%，%s/s）   ", humanSize(cur), humanSize(total), pct, humanSize(int64(speed)))
				} else {
					fmt.Printf("\r    下载中 %s（%s/s）   ", humanSize(cur), humanSize(int64(speed)))
				}
			}
		}
	}()
	return func() {
		close(done)
		if printed.Load() {
			fmt.Println() // 进度行收尾换行，避免后续输出叠在进度行上
		}
	}
}

func downloadFileToPath(rawURL, destination string) error {
	// 三个实测结论（本地代理坑）：
	// 1. 自定义 Transport 不会自动读 http_proxy/https_proxy 环境变量，必须显式
	//    Proxy: http.ProxyFromEnvironment，否则直连 GitHub 必超时
	// 2. 部分 HTTP/2 代理对 CONNECT 隧道转发大文件稳定 502，强制 HTTP/1.1
	// 3. 慢速代理下大文件总时长不可预估，Client.Timeout 会误杀慢下载：
	//    改用 stallWatchdog（连续 stall 秒无数据才判失败）+ Range 断点续传
	client := &http.Client{Timeout: 0, Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// 建连和 TLS 握手也可能随代理挂死，必须显式超时（OS 默认 TCP 超时要几分钟）
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		TLSHandshakeTimeout:   30 * time.Second,
		ForceAttemptHTTP2:     false,
		ResponseHeaderTimeout: 90 * time.Second,
	}}
	part := destination + ".part"
	// 目标文件已存在（上次运行已完成）时跳过，重跑不重复下载
	if info, err := os.Stat(destination); err == nil && info.Size() > 0 {
		fmt.Printf("    已存在，跳过（%d 字节）\n", info.Size())
		return nil
	}
	// 断点续传：上一次失败留下的 .part 不清空，从已有字节数继续。
	// 候选地址之间共用同一个 .part：gh-proxy 与官方直连提供的是同一个文件，
	// 且两边都支持 Range（实测均返回 206 + content-range），换源续传不会串数据。
	var offset int64
	if info, err := os.Stat(part); err == nil && info.Size() > 0 {
		offset = info.Size()
	}
	const maxAttempts = 10
	// 加速源连续失败且一个字节都没推进时，不必把 10 轮全耗完才回退：
	// 连续 noProgressLimit 轮零进展就换下一个候选，把时间留给官方直连。
	const noProgressLimit = 3
	candidates := ghProxyCandidates(rawURL)
	var lastErr error
	for ci, candidate := range candidates {
		if candidate != rawURL {
			fmt.Printf("    下载源：%s（%s）\n", candidateLabel(candidate, rawURL), candidate)
		} else if ci > 0 {
			fmt.Printf("    回退到%s：%s\n", candidateLabel(candidate, rawURL), candidate)
		}
		// 404 / HTML 错误页属于"这个源不可用"，不在本候选内重试，直接换下一个候选
		switchSource := false
		noProgress := 0
		lastAttemptStart := offset
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			if attempt > 1 {
				if offset > lastAttemptStart {
					noProgress = 0
				} else {
					noProgress++
				}
				// 只在还有下一个候选时才提前换源：最后一个候选（官方直连）仍按 10 轮跑满
				if noProgress >= noProgressLimit && ci < len(candidates)-1 {
					fmt.Printf("    连续 %d 轮无进展，%s不可用，换下一个下载源...\n", noProgress, candidateLabel(candidate, rawURL))
					break
				}
				reason := ""
				if lastErr != nil {
					reason = fmt.Sprintf("，上次失败：%v", lastErr)
				}
				fmt.Printf("    重试 %d/%d（已下载 %s，续传%s）...\n", attempt, maxAttempts, humanSize(offset), reason)
				time.Sleep(2 * time.Second)
			}
			lastAttemptStart = offset
			req, err := http.NewRequest(http.MethodGet, candidate, nil)
			if err != nil {
				return err
			}
			req.Header.Set("User-Agent", "k8s-offline-install/1.0")
			if offset > 0 {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			}
			// 建连/等响应阶段也给反馈：经代理连 GitHub 可能要几十秒，
			// 完全静默会让人以为又卡死了（进度显示只在开始传数据后才有）
			waitDone := make(chan struct{})
			waitExited := make(chan struct{})
			waitPrinted := &atomic.Bool{}
			go func() {
				defer close(waitExited)
				waitStart := time.Now()
				ticker := time.NewTicker(2 * time.Second)
				defer ticker.Stop()
				for {
					select {
					case <-waitDone:
						return
					case <-ticker.C:
						waitPrinted.Store(true)
						fmt.Printf("\r    等待服务器响应（已等待 %ds，经代理连接可能较慢）...   ", int(time.Since(waitStart).Seconds()))
					}
				}
			}()
			resp, err := client.Do(req)
			close(waitDone)
			<-waitExited
			if waitPrinted.Load() {
				fmt.Println()
			}
			if err != nil {
				lastErr = err
				continue
			}
			// 服务器对续传请求的合法响应只有 206（继续）或 200（不支持 Range，重来）
			if resp.StatusCode == http.StatusOK && offset > 0 {
				// 服务器忽略了 Range，本次响应是完整文件：丢弃续传起点
				offset = 0
			}
			if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
				resp.Body.Close()
				lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
				if resp.StatusCode == http.StatusNotFound {
					// 明确的"不存在"：换下一个候选再确认一次；已是最后一个候选则直接失败
					switchSource = true
					break
				}
				continue
			}
			// 代理限流/维护时可能返回 200 + HTML 错误页：release 附件与 raw 文件
			// 正常只会是 application/octet-stream 或 text/plain，出现 text/html 一律判为源不可用
			if ct := resp.Header.Get("Content-Type"); strings.Contains(strings.ToLower(ct), "text/html") {
				resp.Body.Close()
				lastErr = fmt.Errorf("响应为 HTML 页面而非文件（Content-Type: %s），疑似代理错误页", ct)
				switchSource = true
				break
			}
			if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
				resp.Body.Close()
				return err
			}
			// 续传时追加写；从零下载时截断写
			flags := os.O_CREATE | os.O_WRONLY
			if offset > 0 {
				flags |= os.O_APPEND
			} else {
				flags |= os.O_TRUNC
			}
			out, err := os.OpenFile(part, flags, 0o644)
			if err != nil {
				resp.Body.Close()
				return err
			}
			// 进度统计：base=续传起点，total=文件总大小（ContentLength 未知时为 -1）
			counter := &progressCounter{}
			total := resp.ContentLength
			if resp.StatusCode == http.StatusPartialContent && total >= 0 {
				total += offset // 206 的 Content-Length 是剩余字节数，加回起点才是总大小
			}
			stopProgress := startProgressReporter(counter, offset, total)
			watchdog := newStallWatchdog(resp.Body, downloadStallTimeout)
			_, copyErr := io.Copy(io.MultiWriter(out, counter), watchdog)
			stopProgress()
			closeErr := out.Close()
			watchdog.Close()
			if copyErr != nil || closeErr != nil {
				// 记录已落盘字节数供下一轮续传
				if info, statErr := os.Stat(part); statErr == nil {
					offset = info.Size()
				}
				if watchdog.stalled() {
					lastErr = fmt.Errorf("连续 %d 秒无数据（代理停滞，已主动中断）", int(downloadStallTimeout.Seconds()))
				} else if copyErr != nil {
					lastErr = copyErr
				} else {
					lastErr = closeErr
				}
				continue
			}
			// 校验完整性：Content-Length 已知时核对字节数
			if expected := resp.ContentLength; expected >= 0 {
				var got int64
				if info, statErr := os.Stat(part); statErr == nil {
					got = info.Size()
				}
				want := expected
				if resp.StatusCode == http.StatusPartialContent {
					want = expected + offsetAtAttemptStart(offset, resp)
				}
				if want > 0 && got != want {
					offset = got
					lastErr = fmt.Errorf("大小不符：期望 %d，实际 %d", want, got)
					continue
				}
			}
			if info, statErr := os.Stat(part); statErr == nil && info.Size() == 0 {
				lastErr = fmt.Errorf("下载内容为空")
				os.Remove(part)
				continue
			}
			if err := os.Rename(part, destination); err != nil {
				return err
			}
			return nil
		}
		if !switchSource {
			// 本候选已用尽重试次数：换下一个候选（gh-proxy 不可用时回退官方直连）
			continue
		}
		if ci == len(candidates)-1 {
			// 最后一个候选也明确返回 404 / HTML 错误页：不存在就是不存在，不再包装成"重试耗尽"
			return lastErr
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("无可用下载地址")
	}
	return fmt.Errorf("%w（已重试 %d 次，.part 保留待续传）", lastErr, maxAttempts)
}

// offsetAtAttemptStart 返回本轮尝试开始时的续传起点。
// 206 响应的 Content-Length 是剩余字节数，总大小 = 剩余 + 起点。
func offsetAtAttemptStart(current int64, resp *http.Response) int64 {
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		// Content-Range: bytes 123-456/1024
		var start, total int64
		if n, _ := fmt.Sscanf(cr, "bytes %d-%*d/%d", &start, &total); n == 2 && total > 0 {
			return start
		}
	}
	return current
}

func ensureDockerAvailable() error {
	if _, err := exec.LookPath("docker"); err != nil {
		return fmt.Errorf("未找到 docker，请先安装并启动 Docker")
	}
	cmd := exec.Command("docker", "version", "--format", "{{.Server.Version}}")
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("Docker 服务不可用：%v（%s）", err, strings.TrimSpace(string(output)))
	}
	return nil
}

type dockerRunFunc func(args ...string) error

func collectRPMPackages(plan *OfflinePackagePlan, stagingDir string, dockerRun dockerRunFunc) error {
	const script = `set -euo pipefail
export LANG=C
PROXY_PKG="${KUBE_PROXY_PACKAGE:?kube-proxy 系统包未指定}"
TARGET_ARCH="${TARGET_ARCH:?目标架构未指定}"
# 容器本身用本机原生架构运行；下载目标架构依赖由 dnf --forcearch 完成。
# 关键点（均经实测）：
# 1. --installroot 的 fakeroot 里 rpmdb 为空，dnf 检测不到 $releasever，
#    必须显式传 --releasever（从容器 os-release 动态取主版本号）。
# 2. 复制容器原生 repo + dnf vars + os-release + GPG keys 到 fakeroot，
#    mirrorlist 服务按真实 releasever 正常分发（对固定 baseurl 写死镜像更通用）。
# 3. --forcearch 指定目标架构（如 aarch64 容器下载 x86_64 包），纯文本层依赖解析，
#    不执行包内二进制，下载结果零容器架构混入。
RELVER="$(grep -oP '(?<=^VERSION_ID=")[^"]+' /etc/os-release | cut -d. -f1)"
[ -n "$RELVER" ] || { echo "无法从 os-release 解析 releasever" >&2; exit 1; }
# dnf 架构命名：x86_64 / aarch64（与 GOARCH amd64/arm64 不同名，需转换）
case "$TARGET_ARCH" in
  amd64) DNFArch=x86_64 ;;
  arm64) DNFArch=aarch64 ;;
  *) echo "不支持的 RPM 目标架构：$TARGET_ARCH" >&2; exit 1 ;;
esac
dnf -y install dnf-plugins-core
cat > /etc/yum.repos.d/kubernetes.repo <<EOF
[kubernetes]
name=Kubernetes
baseurl=https://pkgs.k8s.io/core:/stable:/v${K8S_MINOR}/rpm/
enabled=1
gpgcheck=1
gpgkey=https://pkgs.k8s.io/core:/stable:/v${K8S_MINOR}/rpm/repodata/repomd.xml.key
EOF
FAKEROOT=/tmp/offline-fakeroot
rm -rf "$FAKEROOT"
mkdir -p "$FAKEROOT"/etc/yum.repos.d "$FAKEROOT"/etc/dnf/vars "$FAKEROOT"/etc/pki
cp -a /etc/os-release "$FAKEROOT"/etc/os-release
cp -a /etc/yum.repos.d/. "$FAKEROOT"/etc/yum.repos.d/
cp -a /etc/dnf/vars/. "$FAKEROOT"/etc/dnf/vars/ 2>/dev/null || true
cp -a /etc/pki/rpm-gpg "$FAKEROOT"/etc/pki/ 2>/dev/null || true
dnfopts=(--releasever="$RELVER" --forcearch="$DNFArch" --installroot="$FAKEROOT")
PKG_VER=$(dnf -q "${dnfopts[@]}" --showduplicates list kubelet --disableexcludes=kubernetes | awk '/^kubelet\./ {print $2}' | grep -F "${K8S_VERSION#v}-" | tail -1)
if [ -z "$PKG_VER" ]; then
  echo "未在 v${K8S_MINOR} 仓库找到 Kubernetes ${K8S_VERSION}" >&2
  exit 1
fi
echo ">>> Kubernetes RPM 完整版本：$PKG_VER"
echo ">>> 跨架构收集：容器 $(uname -m) → 目标 $DNFArch"
mkdir -p /out/rpms
dnf -y "${dnfopts[@]}" --disableexcludes=kubernetes install --downloadonly --downloaddir=/out/rpms \
  "kubelet-$PKG_VER" "kubeadm-$PKG_VER" "kubectl-$PKG_VER" \
  kubernetes-cni cri-tools chrony bash-completion "$PROXY_PKG"
ls /out/rpms/*.rpm >/dev/null
chmod 0644 /out/rpms/*.rpm
`
	containerArch := runtime.GOARCH
	fmt.Fprintf(os.Stderr, ">>> 使用 %s 解析并下载 RPM 及全部依赖（容器 linux/%s 原生运行，目标 %s）\n", plan.CollectorImage, containerArch, plan.Arch)
	if err := dockerRun("pull", "--platform", "linux/"+containerArch, plan.CollectorImage); err != nil {
		return err
	}
	return dockerRun("run", "--rm", "--platform", "linux/"+containerArch,
		"-v", stagingDir+":/out", "-e", "K8S_VERSION="+plan.KubernetesVersion,
		"-e", "K8S_MINOR="+minorOf(plan.KubernetesVersion),
		"-e", "KUBE_PROXY_PACKAGE="+plan.KubeProxySystemPackage,
		"-e", "TARGET_ARCH="+plan.Arch, plan.CollectorImage, "bash", "-c", script)
}

func collectDEBPackages(plan *OfflinePackagePlan, stagingDir string, dockerRun dockerRunFunc) error {
	const script = `set -euo pipefail
export LANG=C
export DEBIAN_FRONTEND=noninteractive
PROXY_PKG="${KUBE_PROXY_PACKAGE:?kube-proxy 系统包未指定}"
TARGET_ARCH="${TARGET_ARCH:?目标架构未指定}"
# 容器本身用本机原生架构运行；下载目标架构 deb 由 dpkg --add-architecture + apt 完成。
# 关键点（均经实测）：
# 1. dpkg --add-architecture 后必须按架构拆分 apt 源：ports.ubuntu.com 只有 arm64 等
#    非 amd64 架构索引，amd64 必须指向 archive.ubuntu.com（deb822 默认源需删除重建）。
# 2. apt-get download 优先用 "pkg:$TARGET_ARCH" 精确下载；个别包（k8s 三件套带 =版本、
#    纯架构无关 _all 包）不带后缀才成功，故做带回退。
# 3. apt-rdepends 依赖解析对 "pkg:arch" 形式同样有效，闭包按目标架构解析。
HOST_ARCH=$(dpkg --print-architecture)
case "$TARGET_ARCH" in
  amd64) FOREIGN_ARCH=amd64 ;;
  arm64) FOREIGN_ARCH=arm64 ;;
  *) echo "不支持的 DEB 目标架构：$TARGET_ARCH" >&2; exit 1 ;;
esac
if [ "$HOST_ARCH" = "$FOREIGN_ARCH" ]; then
  # 容器架构 == 目标架构，无需外部架构，沿用系统默认源
  echo ">>> 容器架构 $HOST_ARCH 即目标架构，无需跨架构配置"
else
  dpkg --add-architecture "$FOREIGN_ARCH"
  CODENAME="$(. /etc/os-release && echo "$VERSION_CODENAME")"
  [ -n "$CODENAME" ] || { echo "无法解析发行版 codename" >&2; exit 1; }
  if grep -qs "ports.ubuntu.com" /etc/apt/sources.list /etc/apt/sources.list.d/* 2>/dev/null; then
    # Ubuntu 场景：ports.ubuntu.com 只有非 amd64 架构索引，amd64 必须指向 archive.ubuntu.com，
    # 必须按架构拆源。suite 从 codename 动态生成（noble/jammy/...），不能硬编码。
    # 原有源（sources.list / deb822）不带 arch 限制，拆源后会被拿来拉目标架构索引 → 404，
    # 必须整体替换为按架构显式限定的源。
    rm -f /etc/apt/sources.list.d/ubuntu.sources
    mv /etc/apt/sources.list /etc/apt/sources.list.bak-crossarch 2>/dev/null || true
    cat > /etc/apt/sources.list.d/split-arch.list <<EOF
deb [arch=$HOST_ARCH] http://ports.ubuntu.com/ubuntu-ports $CODENAME main restricted universe multiverse
deb [arch=$HOST_ARCH] http://ports.ubuntu.com/ubuntu-ports $CODENAME-updates main restricted universe multiverse
deb [arch=$FOREIGN_ARCH] http://archive.ubuntu.com/ubuntu $CODENAME main restricted universe multiverse
deb [arch=$FOREIGN_ARCH] http://archive.ubuntu.com/ubuntu $CODENAME-updates main restricted universe multiverse
EOF
  fi
  # Debian 场景：deb.debian.org 双架构索引齐全，dpkg --add-architecture 后无需改源
fi
apt-get update
apt-get install -y --no-install-recommends apt-rdepends curl ca-certificates gnupg
install -d -m 0755 /etc/apt/keyrings
curl -fsSL "https://pkgs.k8s.io/core:/stable:/v${K8S_MINOR}/deb/Release.key" | gpg --dearmor -o /etc/apt/keyrings/kubernetes-apt-keyring.gpg
echo "deb [arch=$FOREIGN_ARCH signed-by=/etc/apt/keyrings/kubernetes-apt-keyring.gpg] https://pkgs.k8s.io/core:/stable:/v${K8S_MINOR}/deb/ /" > /etc/apt/sources.list.d/kubernetes.list
apt-get update
DEB_VER=$(apt-cache madison kubeadm | awk -F'|' '{gsub(/ /, "", $2); print $2}' | grep "^${K8S_VERSION#v}-" | tail -1)
if [ -z "$DEB_VER" ]; then
  echo "未在 v${K8S_MINOR} 仓库找到 Kubernetes ${K8S_VERSION}" >&2
  exit 1
fi
echo ">>> Kubernetes DEB 完整版本：$DEB_VER"
echo ">>> 跨架构收集：容器 $HOST_ARCH → 目标 $FOREIGN_ARCH"
mkdir -p /out/debs
apt-rdepends "kubelet:$FOREIGN_ARCH" "kubeadm:$FOREIGN_ARCH" "kubectl:$FOREIGN_ARCH" \
  kubernetes-cni cri-tools chrony bash-completion "$PROXY_PKG" \
  | awk '/^[A-Za-z0-9]/ {print $1}' | sed "s/:any$//; s/:\$(dpkg --print-architecture)$//; s/:$FOREIGN_ARCH$//" | sort -u > /tmp/offline-package-names
while IFS= read -r pkg; do
  [ -n "$pkg" ] || continue
  candidate=$(apt-cache policy "$pkg" | awk '/Candidate:/ {print $2}')
  if [ -z "$candidate" ] || [ "$candidate" = "(none)" ]; then
    continue
  fi
  # 下载优先级（实测结论）：
  # 1. "pkg:$FOREIGN_ARCH"（k8s 三件套加 =版本，语法 pkg:arch=ver）→ 强制目标架构
  # 2. 裸包名回退 → _all 架构无关包（bash-completion/debconf 等）只认裸名
  # 落盘文件名末段核对：只允许目标架构与 _all 架构无关包，其余架构即失败。
  # 不能按"容器原生架构即失败"核对——同架构场景（arm64 容器收 arm64 包）全部包
  # 都是容器架构，会把正确结果误判为混入（实测踩坑：76 个正确 arm64 包全被拒）。
  spec="$pkg"
  case "$pkg" in
    kubelet|kubeadm|kubectl) spec="$pkg:$FOREIGN_ARCH=$DEB_VER" ;;
    *) spec="$pkg:$FOREIGN_ARCH" ;;
  esac
  if ! (cd /out/debs && apt-get download "$spec" 2>/dev/null); then
    spec="$pkg"
    (cd /out/debs && apt-get download "$spec") || { echo "下载失败：$pkg" >&2; exit 1; }
  fi
done < /tmp/offline-package-names
echo ">>> 架构核对（只允许 $FOREIGN_ARCH 与 all，其余架构即失败）"
BAD=0
for f in /out/debs/*.deb; do
  [ -e "$f" ] || continue
  case "$f" in
    *_"$FOREIGN_ARCH".deb|*_all.deb) ;;
    *) echo "$f"; BAD=$((BAD+1)) ;;
  esac
done
if [ "$BAD" != "0" ]; then
  echo "混入 $BAD 个非目标架构包（目标：$FOREIGN_ARCH），收集失败" >&2
  exit 1
fi
ls /out/debs/kubeadm_*.deb /out/debs/kubelet_*.deb /out/debs/kubectl_*.deb >/dev/null
chmod 0644 /out/debs/*.deb
`
	containerArch := runtime.GOARCH
	fmt.Fprintf(os.Stderr, ">>> 使用 %s 解析并下载 DEB 及全部依赖（容器 linux/%s 原生运行，目标 %s）\n", plan.CollectorImage, containerArch, plan.Arch)
	if err := dockerRun("pull", "--platform", "linux/"+containerArch, plan.CollectorImage); err != nil {
		return err
	}
	return dockerRun("run", "--rm", "--platform", "linux/"+containerArch,
		"-v", stagingDir+":/out", "-e", "K8S_VERSION="+plan.KubernetesVersion,
		"-e", "K8S_MINOR="+minorOf(plan.KubernetesVersion),
		"-e", "KUBE_PROXY_PACKAGE="+plan.KubeProxySystemPackage,
		"-e", "TARGET_ARCH="+plan.Arch, plan.CollectorImage, "bash", "-c", script)
}

func collectSystemPackages(plan *OfflinePackagePlan, stagingDir string) error {
	return collectSystemPackagesWithDocker(plan, stagingDir, runDocker)
}

// collectAnsiblePipWheels 在本机原生架构的 Linux 容器里执行 pip download，
// 把 Ansible 及全部 Python 依赖下载为目标架构的 wheel（含 cryptography 等二进制包，
// 平台标签必须匹配客户控制机架构）。跨架构关键点（实测）：
//   - pip download --platform 可多次传入，覆盖 manylinux2014/2_17/2_28 等标签系列，
//     否则 cryptography→cffi 的依赖解析会因平台标签过窄报 ResolutionImpossible；
//   - --abi 需同时给 cp 版本和 abi3（cryptography 用 cp311-abi3 标签发布）。
//
// 服务器端 deploy.sh 用该目录做 venv 离线安装，避免污染系统 Python。
func collectAnsiblePipWheels(plan *OfflinePackagePlan, stagingDir string, dockerRun dockerRunFunc) error {
	const script = `set -euo pipefail
export LANG=C
export DEBIAN_FRONTEND=noninteractive
TARGET_ARCH="${TARGET_ARCH:?目标架构未指定}"
case "$TARGET_ARCH" in
  amd64) PLAT_SUFFIX=x86_64 ;;
  arm64) PLAT_SUFFIX=aarch64 ;;
  *) echo "不支持的 wheel 目标架构：$TARGET_ARCH" >&2; exit 1 ;;
esac
if command -v apt-get >/dev/null 2>&1; then
  apt-get update
  apt-get install -y --no-install-recommends python3 python3-pip ca-certificates
else
  dnf -y install python3 python3-pip ca-certificates
fi
mkdir -p /out/ansible-pip-pkgs
PYVER=$(python3 -c 'import sys; print("%d.%d" % sys.version_info[:2])')
# pip 的 --implementation 只认小写缩写（cp/pp/jy），platform.python_implementation()
# 返回的 CPython 大写全名会静默匹配不到任何 wheel（实测踩坑），必须换算
PYIMPL=$(python3 -c 'import sys; n=sys.implementation.name; print({"cpython":"cp","pypy":"pp"}.get(n, n[:2]))')
ABI="${PYIMPL}${PYVER/./}"
echo ">>> 跨架构 wheel 收集：容器 $(uname -m)，Python $PYVER ($PYIMPL)，ABI $ABI，目标 $PLAT_SUFFIX"
# ansible 与 pip/setuptools/wheel 同一条命令下载：统一依赖解析，避免 packaging
# 等公共依赖出现多版本 wheel 并存。后三个是纯 Python wheel（py3-none-any），
# 不受 --platform/--abi 限定影响，供控制机 venv 引导 pip 用——
# Ubuntu/Debian 控制机默认无 ensurepip（python3-venv 未装），deploy.sh 用
# python3 -m venv --without-pip 建环境后执行 pip wheel 里的 pip 完成引导。
python3 -m pip download ansible pip setuptools wheel --only-binary=:all: \
  --platform "manylinux2014_$PLAT_SUFFIX" \
  --platform "manylinux_2_17_$PLAT_SUFFIX" \
  --platform "manylinux_2_28_$PLAT_SUFFIX" \
  --platform "manylinux_2_34_$PLAT_SUFFIX" \
  --platform "manylinux_2_39_$PLAT_SUFFIX" \
  --python-version "$PYVER" \
  --implementation "$PYIMPL" \
  --abi "$ABI" \
  --abi abi3 \
  --dest /out/ansible-pip-pkgs
ls /out/ansible-pip-pkgs/*.whl >/dev/null
chmod 0644 /out/ansible-pip-pkgs/*.whl
`
	containerArch := runtime.GOARCH
	fmt.Fprintf(os.Stderr, ">>> 使用 %s 收集 Ansible pip wheel（容器 linux/%s 原生运行，目标 %s，服务器端 venv 离线安装用）\n", plan.CollectorImage, containerArch, plan.Arch)
	if err := dockerRun("pull", "--platform", "linux/"+containerArch, plan.CollectorImage); err != nil {
		return err
	}
	return dockerRun("run", "--rm", "--platform", "linux/"+containerArch,
		"-v", stagingDir+":/out", "-e", "TARGET_ARCH="+plan.Arch, plan.CollectorImage, "bash", "-c", script)
}

func collectSystemPackagesWithDocker(plan *OfflinePackagePlan, stagingDir string, dockerRun dockerRunFunc) error {
	absoluteDir, err := filepath.Abs(stagingDir)
	if err != nil {
		return err
	}
	if plan.PackageFamily == "rpm" {
		err = collectRPMPackages(plan, absoluteDir, dockerRun)
	} else {
		err = collectDEBPackages(plan, absoluteDir, dockerRun)
	}
	if err != nil {
		return fmt.Errorf("节点系统包收集失败：%v", err)
	}
	if err := collectAnsiblePipWheels(plan, absoluteDir, dockerRun); err != nil {
		return fmt.Errorf("Ansible pip wheel 收集失败：%v", err)
	}
	return nil
}

type packageDownloadFunc func(rawURL, destination string) error
type systemPackageCollector func(plan *OfflinePackagePlan, stagingDir string) error

func writeKubeProxyConfiguration(plan *OfflinePackagePlan, stagingDir string) error {
	content := fmt.Sprintf(`# 根据 Kubernetes %s 自动选择；依据：%s
# 配套 Ansible playbook 会把本片段合并到完整 kubeadm init 配置。
apiVersion: kubeproxy.config.k8s.io/v1alpha1
kind: KubeProxyConfiguration
mode: %s
`, plan.KubernetesVersion, plan.KubeProxyModeReason, plan.KubeProxyMode)
	return os.WriteFile(filepath.Join(stagingDir, "kube-proxy-config.yaml"), []byte(content), 0o644)
}

func releaseArchiveDirectory(version, target, arch string) string {
	name := fmt.Sprintf("k8s-offline-packages-%s-%s-linux-%s", target, version, arch)
	return filepath.Join(archiveDirectory, name)
}

func offlinePackageOutputPaths(plan *OfflinePackagePlan) (string, string) {
	// 解压材料和压缩包统一放在版本归档目录：不同版本/系统/架构互不干扰。
	outDir := filepath.Join(releaseArchiveDirectory(plan.KubernetesVersion, plan.Target, plan.Arch),
		fmt.Sprintf("k8s-offline-packages-%s-%s-linux-%s", plan.Target, plan.KubernetesVersion, plan.Arch))
	archivePath := outDir + ".tar.gz"
	return outDir, archivePath
}

func collectOfflinePackagesWith(plan *OfflinePackagePlan, download packageDownloadFunc, collect systemPackageCollector) (string, error) {
	outDir, archivePath := offlinePackageOutputPaths(plan)
	stagingDir := outDir + ".tmp"
	if err := os.MkdirAll(stagingDir, 0o755); err != nil {
		return "", err
	}
	for i, resource := range plan.Resources {
		fmt.Printf(">>> [%d/%d] 下载 %s\n", i+1, len(plan.Resources), resource.Path)
		if err := download(resource.URL, filepath.Join(stagingDir, resource.Path)); err != nil {
			return "", fmt.Errorf("下载 %s 失败：%v（%s）", resource.Path, err, resource.URL)
		}
	}
	if err := collect(plan, stagingDir); err != nil {
		return "", fmt.Errorf("收集系统安装包失败：%v", err)
	}
	if err := writeKubeProxyConfiguration(plan, stagingDir); err != nil {
		return "", fmt.Errorf("写入 kube-proxy 配置失败：%v", err)
	}
	manifest, err := yaml.Marshal(plan)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "offline-packages.yaml"), manifest, 0o644); err != nil {
		return "", err
	}
	if err := os.RemoveAll(outDir); err != nil {
		return "", err
	}
	if err := os.Rename(stagingDir, outDir); err != nil {
		return "", err
	}
	// rename 成功后 stagingDir 已不存在，defer 为空操作；失败路径保留 .tmp 供续传
	if err := createTarGzip(outDir, archivePath); err != nil {
		return "", fmt.Errorf("生成安装包压缩包失败：%v", err)
	}
	if err := writeSHA256(archivePath); err != nil {
		return "", fmt.Errorf("生成安装包 SHA256 失败：%v", err)
	}
	return archivePath, nil
}

func collectOfflinePackages(plan *OfflinePackagePlan) (string, error) {
	if err := ensureDockerAvailable(); err != nil {
		return "", err
	}
	return collectOfflinePackagesWith(plan, downloadFileToPath, collectSystemPackages)
}

// reportExistingOutputs 列出指定版本归档目录中已生成的产物。
func reportExistingOutputs(version, target, arch string) []string {
	releaseDir := releaseArchiveDirectory(version, target, arch)
	entries, err := os.ReadDir(releaseDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".tar.gz") {
			names = append(names, entry.Name())
		}
	}
	return names
}

// offerOfflinePackageDownload 展示安装包计划并下载；完成后自动接力镜像收集，
// 一次运行完成全部离线资源收集。
// runState 是本次向导的运行时状态（含用户刚选的 kube-proxy 模式），优先于磁盘：
// 向导流程里内存 state 要等清单生成成功才落盘，此函数若重新 load 磁盘，
// 在「Markdown 写入失败 / 版本或模式刚换」时会拿到旧值，用户本次的选择丢失。
// runState 为 nil（主菜单 3 补下载路径）时回退读磁盘。
func offerOfflinePackageDownload(r *bufio.Reader, v *Version, arch string, plugin *PluginResult, preferred string, runState *GenerationState) error {
	target, err := choosePackageTarget(r, preferred)
	if err != nil {
		return err
	}
	planState := runState
	if planState == nil {
		planState, _ = loadGenerationState()
	}
	plan, err := buildOfflinePackagePlan(v, arch, plugin, target, planState)
	if err != nil {
		return err
	}

	// 产物已齐全时先告知现状，让用户决定重下还是退出，避免误覆盖已有离线资源。
	// 整合包生成后会自动清理单独包，目录里最终只有 bundle 一个压缩包。
	expectedBundle := bundleOutputPath(plan.KubernetesVersion, plan.Target, plan.Arch)
	if _, bundleErr := os.Stat(expectedBundle); bundleErr == nil {
		existing := reportExistingOutputs(plan.KubernetesVersion, plan.Target, plan.Arch)
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, ">>> 检测到该版本/系统/架构的整合包已存在："))
		for _, name := range existing {
			fmt.Fprintf(os.Stderr, "    - %s\n", name)
		}
		fmt.Fprintf(os.Stderr, "    目录：%s\n", releaseArchiveDirectory(plan.KubernetesVersion, plan.Target, plan.Arch))
		if !confirmAction(r, "是否仍然重新下载全部资源（覆盖以上产物）") {
			fmt.Println("已保留现有产物，可退出后直接上传使用。")
			return nil
		}
	}

	printOfflinePackagePlan(plan)
	if !confirmAction(r, "是否现在下载以上 Ansible 完全离线安装包") {
		fmt.Println("已跳过安装包下载；稍后可在主菜单选择 3。")
		return nil
	}
	outDir, expectedArchive := offlinePackageOutputPaths(plan)
	proceed, err := confirmOverwriteExisting(r, "安装包产物", outDir, expectedArchive, expectedArchive+".sha256", expectedBundle, expectedBundle+".sha256")
	if err != nil || !proceed {
		return err
	}
	archivePath, err := collectOfflinePackages(plan)
	if err != nil {
		return err
	}
	if state, stateErr := loadGenerationState(); stateErr == nil && state != nil {
		state.PackageTarget = target.ID
		if err := saveGenerationState(state); err != nil {
			fmt.Fprintf(os.Stderr, ">>> 保存安装包目标系统失败：%v\n", err)
		}
	}
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, ">>> 离线安装包下载完成："+archivePath))
	fmt.Fprintf(os.Stderr, ">>> SHA256 校验文件：%s.sha256\n", archivePath)

	// 安装包就绪后自动接力镜像检测和下载，一次运行完成全部离线资源收集；
	// 镜像失败不影响已生成的安装包，可稍后在主菜单选择 2 单独补下载。
	provider := ""
	if state, stateErr := loadGenerationState(); stateErr == nil && state != nil {
		provider = state.AccelerationProvider
	}
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cBold, ">>> 接下来自动检测并下载镜像（安装包已完成，无需再次运行）"))
	if err := runImageCollection(r, provider, plan.Arch, plan.KubernetesVersion, plan.Target); err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("警告：镜像收集未完成（%v）", err)))
		fmt.Fprintf(os.Stderr, ">>> 安装包已生成；稍后运行 go run k8s-offline-install.go 选择 2 可单独补下载镜像（已导出的镜像会自动跳过，只补拉失败的）\n")
		return nil
	}
	// 按实际文件确认镜像资源是否真的就绪，不能想当然认为就绪。
	// 注意：bundle 生成后单独镜像包会被清理（合并进整合包），此时以 bundle 为准。
	_, imageArchive := imageOutputPaths(plan.KubernetesVersion, plan.Target, plan.Arch)
	bundlePath := bundleOutputPath(plan.KubernetesVersion, plan.Target, plan.Arch)
	_, imageStatErr := os.Stat(imageArchive)
	_, bundleStatErr := os.Stat(bundlePath)
	if imageStatErr != nil && bundleStatErr != nil {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, ">>> 镜像包未生成；仅安装包完成，还不能上传服务器"))
		fmt.Fprintf(os.Stderr, ">>> 请重新运行 go run k8s-offline-install.go，在镜像覆盖提示时输入 y\n")
		return nil
	}
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 全部离线资源已就绪：%s", releaseArchiveDirectory(plan.KubernetesVersion, plan.Target, plan.Arch))))
	if bundleStatErr == nil {
		printUploadDeployHints(bundlePath)
	} else {
		fmt.Fprintf(os.Stderr, ">>> 请将版本归档目录中的整合包及 .sha256 两个文件上传到客户控制机\n")
	}
	return nil
}

func runOfflinePackageCollection(r *bufio.Reader) error {
	state, err := loadGenerationState()
	if err != nil {
		return err
	}
	if state == nil || state.KubernetesVersion == "" || state.Arch == "" {
		return fmt.Errorf("未找到已生成的版本和架构状态，请先选择 1 新获取资源")
	}
	v, err := versionFromRaw(state.KubernetesVersion)
	if err != nil {
		return fmt.Errorf("上次状态错误：%v", err)
	}
	plugin, err := pluginResultFromState(state)
	if err != nil {
		return err
	}
	// 沿用提示同样展示 kube-proxy 模式：有显式选择用选择值，否则按版本自动推荐
	proxyHint := state.KubeProxyMode
	if proxyHint == "" {
		proxyHint, _, _ = kubeProxyPolicy(v)
		if proxyHint != "" {
			proxyHint += "（自动推荐）"
		}
	}
	fmt.Fprintf(os.Stderr, ">>> 沿用上次配置：K8s %s，架构 %s，插件 %s %s，kube-proxy %s\n", v.Raw, state.Arch, plugin.Name, plugin.Version, proxyHint)
	return offerOfflinePackageDownload(r, v, state.Arch, plugin, state.PackageTarget, state)
}

// ==================== 输出 ====================
// printRow 打印一行镜像表格：组件、镜像名蓝 + tag 绿、用途灰
// 彩色镜像列用 padTo 按可见宽度补齐，保证各行列对齐
func printRow(e ImageEntry) {
	name, tag := splitImageTag(e.Image)
	img := cOut(cBlue, name)
	if tag != "" {
		img += cOut(cGreen, ":"+tag)
	}
	fmt.Printf("  %-26s %s %s\n", e.Component, padTo(img, 58), cOut(cGray, e.Usage))
}

// printGroupHeader 打印分组表头（青色加粗）
func printGroupHeader(title string) {
	fmt.Println("\n" + cOut(cBold+cCyan, title))
}

// classifyImages 按 MasterOnly 把全部镜像分成 仅master / 仅node / 全节点 三组
// （当前数据源没有仅 node 的镜像，该组恒空，汇总区如实显示"无"）
func classifyImages(k8s []ImageEntry, plugin *PluginResult) (mOnly, nOnly, both []string) {
	add := func(e ImageEntry) {
		switch {
		case e.MasterOnly:
			mOnly = append(mOnly, e.Image)
		default: // MasterOnly=false = 所有节点都要
			both = append(both, e.Image)
		}
	}
	for _, e := range k8s {
		add(e)
	}
	for _, e := range plugin.Images {
		add(e)
	}
	return
}

// state 携带用户选择的 kube-proxy 模式（可为 nil：只看版本自动推荐）。
func printResult(v *Version, arch string, k8s []ImageEntry, plugin *PluginResult, state *GenerationState) {
	eol := v.Minor <= eolMaxMinor
	line := "============================================================"
	mOnly, nOnly, both := classifyImages(k8s, plugin)
	fmt.Println()
	fmt.Println(cOut(cBold+cCyan, line))
	fmt.Printf(" %s\n", cOut(cBold, fmt.Sprintf("k8s %s 离线安装镜像清单（架构：linux/%s，插件：%s %s）",
		cOut(cGreen, v.Raw), arch, plugin.Name, plugin.Version)))
	fmt.Printf(" %s\n", cOut(cGray, "生成时间："+time.Now().Format("2006-01-02 15:04")))
	fmt.Println(cOut(cBold+cCyan, line))
	if eol {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> 提示：k8s 1.%d 上游已停止维护（EOL），生产环境建议使用维护中的分支", v.Minor)))
	}

	// 兼容性结论：在列=绿色，警告/查询失败=黄色
	noteColor := cYel
	if strings.Contains(plugin.Note, "在列") {
		noteColor = cGreen
	}
	fmt.Printf("\n 兼容性：%s\n", cOut(noteColor, plugin.Note))
	if mode, reason, _, err := resolveKubeProxyPolicyState(state, v); err == nil {
		fmt.Printf(" kube-proxy 生效模式：%s\n", cOut(cGreen, mode))
		fmt.Printf(" 选择依据：%s\n", cOut(cGray, reason))
	}

	// ---- 下载内容总览（数量速览；每项用途见下方分组明细）----
	printGroupHeader("── 下载内容总览 ─────────────────────────────────────")
	fmt.Printf("  %s\n", cOut(cGray, fmt.Sprintf("镜像 %d 个：仅 master %d 个 ｜ 仅 node %d 个 ｜ master 和 node 都需要 %d 个",
		len(mOnly)+len(nOnly)+len(both), len(mOnly), len(nOnly), len(both))))
	fmt.Printf("  %s\n", cOut(cGray, fmt.Sprintf("文件 %d 个：网络插件部署清单（在 master 上 kubectl apply 部署）", len(plugin.Files))))

	// ---- 镜像明细（组件 + 完整地址 + 用途）----
	printGroupHeader("── 控制平面镜像（仅 master）─────────────────────────")
	fmt.Printf("  %s\n", cOut(cGray, fmt.Sprintf("%-26s %-58s %s", "组件", "镜像（含版本 tag）", "用途")))
	for _, e := range k8s {
		if e.MasterOnly {
			printRow(e)
		}
	}
	printGroupHeader("── 全节点镜像（master + 所有 node）──────────────────")
	fmt.Printf("  %s\n", cOut(cGray, fmt.Sprintf("%-26s %-58s %s", "组件", "镜像（含版本 tag）", "用途")))
	for _, e := range k8s {
		if !e.MasterOnly {
			printRow(e)
		}
	}
	printGroupHeader(fmt.Sprintf("── 网络插件镜像（%s %s，master 和 node 都要）─────────", plugin.Name, plugin.Version))
	fmt.Printf("  %s\n", cOut(cGray, fmt.Sprintf("%-26s %-58s %s", "组件", "镜像（含版本 tag）", "用途")))
	for _, e := range plugin.Images {
		printRow(e)
	}

	// ---- 文件明细（文件名 + 完整地址 + 用途 + 适用节点）----
	printGroupHeader(fmt.Sprintf("── 需要下载的文件（%d 个）────────────────────────────", len(plugin.Files)))
	for _, f := range plugin.Files {
		fn := f.URL
		if i := strings.LastIndex(fn, "/"); i >= 0 {
			fn = fn[i+1:]
		}
		fmt.Printf("  %s\n", cOut(cBlue, fn))
		fmt.Printf("      %s\n", cOut(cBlue, f.URL))
		fmt.Printf("      %s｜适用节点：%s\n", cOut(cGray, f.Desc), cOut(cGray, f.ApplyOn))
	}

	// ---- 一键复制汇总区（只含需要下载的内容，无说明文字）----
	fmt.Println()
	fmt.Println(cOut(cBold+cCyan, line))
	fmt.Printf(" %s\n", cOut(cBold, "一键复制汇总区（只含需要下载的内容，按节点区分）"))
	fmt.Println(cOut(cBold+cCyan, line))

	printCopyGroup := func(title string, imgs []string, emptyNote string) {
		fmt.Printf("\n%s\n", cOut(cBold+cCyan, title))
		if len(imgs) == 0 {
			fmt.Println(cOut(cGray, emptyNote))
			return
		}
		for _, img := range imgs {
			fmt.Println(cOut(cBlue, img))
		}
	}
	printCopyGroup("[1] master 节点需要下载的镜像", mOnly, "（无）")
	printCopyGroup("[2] node 节点需要下载的镜像", nOnly, "（无：当前清单中没有仅 node 节点需要的镜像）")
	printCopyGroup("[3] master 和 node 都需要下载的镜像", both, "（无）")

	fmt.Printf("\n%s\n", cOut(cBold+cCyan, "[4] 需要下载的文件"))
	fileScopes := []struct{ key, note string }{
		{"master", "下载后在 master 上 kubectl apply 部署"},
		{"node", "下载后在各 node 节点上使用"},
	}
	fileCnt := 0
	for _, sc := range fileScopes {
		var urls []string
		for _, f := range plugin.Files {
			if f.ApplyOn == sc.key {
				urls = append(urls, f.URL)
			}
		}
		if len(urls) == 0 {
			continue
		}
		fmt.Println(cOut(cGray, "# "+sc.key+" 节点："+sc.note))
		for _, u := range urls {
			fmt.Println(cOut(cBlue, u))
			fileCnt++
		}
	}
	if fileCnt == 0 {
		fmt.Println(cOut(cGray, "（无）"))
	}

	// ---- 使用提示 ----
	fmt.Println()
	fmt.Println(cOut(cBold+cCyan, line))
	fmt.Printf(" %s\n", cOut(cBold, "使用提示"))
	fmt.Println(cOut(cBold+cCyan, line))
	fmt.Printf(" %s\n", cOut(cGray, "1. 本清单镜像均为多架构 manifest list，下载时按目标架构指定平台："))
	fmt.Printf("       %s\n", cOut(cGray, "docker pull --platform linux/"+arch+" <镜像>"))
	fmt.Printf(" %s\n", cOut(cGray, "2. 离线导入：必须 ctr -n k8s.io images import（kubelet 只查 k8s.io 命名空间）"))
	fmt.Printf(" %s\n", cOut(cGray, "3. pod 网段：flannel 改 kube-flannel.yml 的 Network；calico 取消 CALICO_IPV4POOL_CIDR 注释改成 pod_cidr"))
	fmt.Printf(" %s\n", cOut(cGray, "4. 选择 2 检测并下载镜像；选择 3 下载安装包；两类压缩包共同用于 Ansible 离线安装"))
}

// ==================== 可插拔镜像加速配置 ====================
// image-acceleration.yaml 中每个平台独立配置 enabled；全部关闭时保持原有行为，
// 同时开启多个平台或开启未知平台会明确报错。新增平台时在此处增加配置解析和地址生成模块。
var (
	reEnvKey       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	reEnvReference = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
)

// readDotEnv 读取 KEY=VALUE 格式的 .env；支持 export 前缀、单双引号和注释。
func readDotEnv(path string) (map[string]string, error) {
	return readEnvAssignments(path, true)
}

// readShellEnvFile 只提取 Shell 文件中的变量赋值，不执行文件；其他 Shell 语法直接忽略。
func readShellEnvFile(path string) (map[string]string, error) {
	return readEnvAssignments(path, false)
}

func readEnvAssignments(path string, strict bool) (map[string]string, error) {
	values := map[string]string{}
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return values, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取凭据文件 %s 失败：%v", path, err)
	}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "\ufeff"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(key)
		if !ok || !reEnvKey.MatchString(key) {
			if strict {
				return nil, fmt.Errorf("解析凭据文件 %s 第 %d 行失败：应为 KEY=VALUE", path, lineNo)
			}
			continue
		}
		value = strings.TrimSpace(value)
		if i := strings.Index(value, " #"); i >= 0 {
			value = strings.TrimSpace(value[:i])
		}
		if value != "" && (value[0] == '\'' || value[0] == '"') {
			quote := value[0]
			if len(value) < 2 || value[len(value)-1] != quote {
				if strict {
					return nil, fmt.Errorf("解析凭据文件 %s 第 %d 行失败：引号未成对", path, lineNo)
				}
				continue
			}
			value = value[1 : len(value)-1]
		}
		values[key] = value
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取凭据文件 %s 失败：%v", path, err)
	}
	return values, nil
}

// loadUCloudCredentials 从 YAML 的 ${ENV_NAME} 引用解析变量名，再按
// “当前目录 .env → 系统环境变量 → ~/.zshrc.local 文件”的顺序取值；不打印密钥内容。
func loadUCloudCredentials(path string, cfg *UCloudConfig) error {
	publicName, err := envReferenceName(cfg.PublicKeyRef, "public_key")
	if err != nil {
		return err
	}
	privateName, err := envReferenceName(cfg.PrivateKeyRef, "private_key")
	if err != nil {
		return err
	}
	values, err := readDotEnv(path)
	if err != nil {
		return err
	}
	fileValues := map[string]string{}
	if home, homeErr := os.UserHomeDir(); homeErr == nil {
		fileValues, err = readShellEnvFile(filepath.Join(home, ".zshrc.local"))
		if err != nil {
			return err
		}
	}
	lookup := func(name string) (string, string) {
		if value := strings.TrimSpace(values[name]); value != "" {
			return value, "当前目录 .env"
		}
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value, "系统环境变量"
		}
		if value := strings.TrimSpace(fileValues[name]); value != "" {
			return value, "~/.zshrc.local 文件"
		}
		return "", ""
	}
	publicKey, publicSource := lookup(publicName)
	privateKey, privateSource := lookup(privateName)
	var missing []string
	if publicKey == "" {
		missing = append(missing, publicName)
	}
	if privateKey == "" {
		missing = append(missing, privateName)
	}
	if len(missing) > 0 {
		return fmt.Errorf("UCloud 凭据 %s 未配置；请设置当前目录 .env、系统环境变量，或在 ~/.zshrc.local 中 export 同名变量", strings.Join(missing, "、"))
	}
	cfg.PublicKey, cfg.PrivateKey = publicKey, privateKey
	fmt.Fprintf(os.Stderr, ">>> UCloud 凭据已加载（%s：%s；%s：%s）\n", publicName, publicSource, privateName, privateSource)
	return nil
}

func envReferenceName(ref, field string) (string, error) {
	matches := reEnvReference.FindStringSubmatch(strings.TrimSpace(ref))
	if len(matches) != 2 {
		return "", fmt.Errorf("UCloud %s 必须写环境变量引用，例如 ${UCLOUD_PUBLIC_KEY}；不要填写真实密钥", field)
	}
	return matches[1], nil
}

func readAccelerationModules() (map[string]yaml.Node, error) {
	path := os.Getenv("IMAGE_ACCELERATION_CONFIG")
	if path == "" {
		path = "image-acceleration.yaml"
	}
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]yaml.Node{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取镜像加速配置 %s 失败：%v", path, err)
	}
	var root struct {
		ImageAcceleration map[string]yaml.Node `yaml:"image_acceleration"`
	}
	if err := yaml.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("解析 YAML 配置 %s 失败：%v", path, err)
	}
	if len(root.ImageAcceleration) == 0 {
		return nil, fmt.Errorf("配置 %s 缺少 image_acceleration 平台模块", path)
	}
	return root.ImageAcceleration, nil
}

func enabledAccelerationProviders(modules map[string]yaml.Node) ([]string, error) {
	enabled := map[string]bool{}
	for name, node := range modules {
		var module struct {
			Enabled bool `yaml:"enabled"`
		}
		if err := node.Decode(&module); err != nil {
			return nil, fmt.Errorf("解析平台 %s 的 enabled 配置失败：%v", name, err)
		}
		if module.Enabled {
			enabled[name] = true
		}
	}
	var providers []string
	for _, name := range []string{"daocloud", "ghproxy", "ucloud"} {
		if enabled[name] {
			providers = append(providers, name)
			delete(enabled, name)
		}
	}
	if len(enabled) > 0 {
		var unknown []string
		for name := range enabled {
			unknown = append(unknown, name)
		}
		sort.Strings(unknown)
		return nil, fmt.Errorf("镜像加速平台 %s 已启用，但当前版本尚未实现", strings.Join(unknown, "、"))
	}
	return providers, nil
}

func chooseAccelerationProvider(r *bufio.Reader, preferred, arch string) (string, error) {
	modules, err := readAccelerationModules()
	if err != nil {
		return "", err
	}
	providers, err := enabledAccelerationProviders(modules)
	if err != nil || len(providers) == 0 {
		return "", err
	}
	// UCloud 仅支持 AMD64：ARM64 目标下直接从菜单隐藏（配置仍保留，AMD64 时可见），
	// 免得用户选了一个必然在后续校验报错的加速源。
	if arch == "arm64" {
		visible := providers[:0]
		for _, name := range providers {
			if name != "ucloud" {
				visible = append(visible, name)
			}
		}
		providers = visible
	}
	defaultProvider := providers[0]
	for _, name := range providers {
		if name == preferred {
			defaultProvider = name
		}
	}
	fmt.Println(cOut(cBold, "请选择镜像加速源："))
	for i, name := range providers {
		desc := "免费，支持 AMD64/ARM64"
		if name == "ghproxy" {
			desc = "免费公益（gh-proxy.org 前缀代理），支持 AMD64/ARM64"
		}
		if name == "ucloud" {
			desc = "需要 AK/SK，当前仅支持 AMD64（ARM64 目标下已隐藏）"
		}
		marker := ""
		if name == defaultProvider {
			marker = "（默认）"
		}
		fmt.Printf("  %s %s%s：%s\n", cOut(cGreen, fmt.Sprintf("%d.", i+1)), name, marker, desc)
	}
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, fmt.Sprintf("请输入序号（回车默认 %s，b=返回上一步/主菜单）: ", defaultProvider)))
		if isBackInput(in) {
			return "", errNavigateBack
		}
		if in == "" {
			return defaultProvider, nil
		}
		for i, name := range providers {
			if in == name || in == fmt.Sprintf("%d", i+1) {
				return name, nil
			}
		}
		if attempt < maxRetries {
			fmt.Fprintln(os.Stderr, cErr(cYel, "输入无效，请选择列表中的加速源"))
		}
	}
	return "", fmt.Errorf("加速源选择连续失败")
}

func loadAccelerationConfig(provider string) (string, *UCloudConfig, error) {
	if provider == "" {
		return "", nil, nil
	}
	modules, err := readAccelerationModules()
	if err != nil {
		return "", nil, err
	}
	node, exists := modules[provider]
	if !exists {
		return "", nil, fmt.Errorf("镜像加速平台 %s 未配置", provider)
	}
	var module struct {
		Enabled bool `yaml:"enabled"`
	}
	if err := node.Decode(&module); err != nil || !module.Enabled {
		return "", nil, fmt.Errorf("镜像加速平台 %s 未启用", provider)
	}
	switch provider {
	case "daocloud":
		var cfg struct {
			AccelerationDomain string `yaml:"acceleration_domain"`
		}
		if err := node.Decode(&cfg); err != nil {
			return "", nil, fmt.Errorf("解析 DaoCloud 配置失败：%v", err)
		}
		if cfg.AccelerationDomain != "m.daocloud.io" {
			return "", nil, fmt.Errorf("DaoCloud acceleration_domain 固定为 m.daocloud.io，收到：%s", cfg.AccelerationDomain)
		}
		return provider, nil, nil
	case "ghproxy":
		var cfg struct {
			AccelerationDomain string `yaml:"acceleration_domain"`
		}
		if err := node.Decode(&cfg); err != nil {
			return "", nil, fmt.Errorf("解析 gh-proxy 配置失败：%v", err)
		}
		if cfg.AccelerationDomain != "gh-proxy.org" {
			return "", nil, fmt.Errorf("ghproxy acceleration_domain 固定为 gh-proxy.org，收到：%s", cfg.AccelerationDomain)
		}
		return provider, nil, nil
	case "ucloud":
		var cfg UCloudConfig
		if err := node.Decode(&cfg); err != nil {
			return "", nil, fmt.Errorf("解析 UCloud 配置失败：%v", err)
		}
		cfg.AccelerationDomain = strings.TrimSpace(cfg.AccelerationDomain)
		cfg.TargetRepository = strings.TrimSpace(cfg.TargetRepository)
		cfg.ProjectID = strings.TrimSpace(cfg.ProjectID)
		if cfg.AccelerationDomain == "" || cfg.TargetRepository == "" {
			return "", nil, fmt.Errorf("UCloud 必填项 acceleration_domain、target_repository 不能为空")
		}
		if cfg.AccelerationDomain != "uhub.service.ucloud.cn" {
			return "", nil, fmt.Errorf("UCloud acceleration_domain 固定为 uhub.service.ucloud.cn，收到：%s", cfg.AccelerationDomain)
		}
		if strings.ContainsAny(cfg.TargetRepository, "/\\ \t\r\n") {
			return "", nil, fmt.Errorf("UCloud target_repository 只能填写实际仓库名（如 996.icu），不能包含路径、空白或协议")
		}
		if err := loadUCloudCredentials(".env", &cfg); err != nil {
			return "", nil, err
		}
		return provider, &cfg, nil
	default:
		return "", nil, fmt.Errorf("镜像加速平台 %s 尚未实现", provider)
	}
}

func buildAcceleratedImages(provider string, cfg *UCloudConfig, k8s []ImageEntry, plugin *PluginResult) ([]AcceleratedImage, error) {
	if provider == "" {
		return nil, nil
	}
	if provider != "daocloud" && provider != "ghproxy" && (provider != "ucloud" || cfg == nil) {
		return nil, fmt.Errorf("不支持的镜像加速平台：%s", provider)
	}
	var result []AcceleratedImage
	seenOriginal := map[string]bool{}
	acceleratedOwner := map[string]string{}
	add := func(entries []ImageEntry) error {
		for _, e := range entries {
			if seenOriginal[e.Image] {
				continue
			}
			seenOriginal[e.Image] = true
			imageName := e.Image
			if i := strings.LastIndex(imageName, "/"); i >= 0 {
				imageName = imageName[i+1:]
			}
			if imageName == "" {
				return fmt.Errorf("无法从原始镜像提取目标镜像名：%s", e.Image)
			}
			// DaoCloud / gh-proxy 都是前缀代理模式：直接在原始镜像前拼接加速域名。
			// gh-proxy 官方格式为 gh-proxy.org/docker/<镜像>（见 https://gh-proxy.com/docs/docker-mirror）
			accelerated := "m.daocloud.io/" + e.Image
			if provider == "ghproxy" {
				accelerated = "gh-proxy.org/docker/" + e.Image
			}
			if provider == "ucloud" {
				accelerated = cfg.AccelerationDomain + "/" + cfg.TargetRepository + "/" + imageName
			}
			if owner, exists := acceleratedOwner[accelerated]; exists && owner != e.Image {
				return fmt.Errorf("目标镜像地址冲突：%s 和 %s 都映射为 %s，请调整命名规则", owner, e.Image, accelerated)
			}
			acceleratedOwner[accelerated] = e.Image
			scope := "all"
			if e.MasterOnly {
				scope = "master"
			}
			result = append(result, AcceleratedImage{Scope: scope, Original: e.Image, Accelerated: accelerated})
		}
		return nil
	}
	if err := add(k8s); err != nil {
		return nil, err
	}
	if err := add(plugin.Images); err != nil {
		return nil, err
	}
	return result, nil
}

func writeAcceleratedImages(images []AcceleratedImage) (string, error) {
	var b strings.Builder
	b.WriteString("scope\toriginal\taccelerated\n")
	for _, img := range images {
		fmt.Fprintf(&b, "%s\t%s\t%s\n", img.Scope, img.Original, img.Accelerated)
	}
	path := filepath.Join(cwd(), acceleratedImagesFile)
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return path, err
	}
	return path, nil
}

// remapAcceleratedImages 把 TSV 中的旧平台加速地址重写为本次 provider 的格式。
// 场景：清单用 daocloud 生成后，"检测镜像"时换选 ghproxy/ucloud——TSV 里还是
// 旧前缀，直接检测会全部"未就绪"。按 original 重新映射即可（同一镜像不同平台
// 前缀不同，digest 不变）。changed 表示是否有实际改动。
func remapAcceleratedImages(provider string, cfg *UCloudConfig, images []AcceleratedImage) ([]AcceleratedImage, bool, error) {
	if provider == "" || len(images) == 0 {
		return images, false, nil
	}
	changed := false
	for i, img := range images {
		var accelerated string
		switch provider {
		case "daocloud":
			accelerated = "m.daocloud.io/" + img.Original
		case "ghproxy":
			accelerated = "gh-proxy.org/docker/" + img.Original
		case "ucloud":
			if cfg == nil {
				return nil, false, fmt.Errorf("UCloud 配置缺失，无法重新映射")
			}
			imageName := img.Original
			if idx := strings.LastIndex(imageName, "/"); idx >= 0 {
				imageName = imageName[idx+1:]
			}
			accelerated = cfg.AccelerationDomain + "/" + cfg.TargetRepository + "/" + imageName
		default:
			return nil, false, fmt.Errorf("不支持的镜像加速平台：%s", provider)
		}
		if img.Accelerated != accelerated {
			images[i].Accelerated = accelerated
			changed = true
		}
	}
	return images, changed, nil
}

func readAcceleratedImages(path string) ([]AcceleratedImage, error) {
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("找不到镜像映射文件 %s，请先执行 go run k8s-offline-install.go 生成", path)
	}
	if err != nil {
		return nil, fmt.Errorf("读取镜像映射文件 %s 失败：%v", path, err)
	}
	var images []AcceleratedImage
	headerSeen := false
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for lineNo := 1; scanner.Scan(); lineNo++ {
		line := strings.TrimSuffix(strings.TrimPrefix(scanner.Text(), "\ufeff"), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if !headerSeen {
			headerSeen = true
			if line != "scope\toriginal\taccelerated" {
				return nil, fmt.Errorf("镜像映射文件 %s 缺少表头 scope/original/accelerated", path)
			}
			continue
		}
		if len(fields) != 3 || fields[1] == "" || fields[2] == "" {
			return nil, fmt.Errorf("镜像映射文件 %s 第 %d 行格式错误，应为 scope、original、accelerated 三列", path, lineNo)
		}
		switch fields[0] {
		case "master", "node", "all":
		default:
			return nil, fmt.Errorf("镜像映射文件 %s 第 %d 行存在未知节点范围：%s", path, lineNo, fields[0])
		}
		images = append(images, AcceleratedImage{Scope: fields[0], Original: fields[1], Accelerated: fields[2]})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("读取镜像映射文件 %s 失败：%v", path, err)
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("镜像映射文件 %s 中没有镜像记录", path)
	}
	return images, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func createTarGzip(sourceDir, archivePath string) error {
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
		return err
	}
	tmpPath := archivePath + ".tmp"
	file, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	walkErr := filepath.Walk(sourceDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(sourceDir, path)
		if err != nil || rel == "." {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = filepath.ToSlash(rel)
		if info.IsDir() {
			header.Name += "/"
		}
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(tw, in)
		closeErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
	if err := tw.Close(); walkErr == nil {
		walkErr = err
	}
	if err := gz.Close(); walkErr == nil {
		walkErr = err
	}
	if err := file.Close(); walkErr == nil {
		walkErr = err
	}
	if walkErr != nil {
		os.Remove(tmpPath)
		return walkErr
	}
	return os.Rename(tmpPath, archivePath)
}

func writeSHA256(archivePath string) error {
	file, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	content := fmt.Sprintf("%x  %s\n", hash.Sum(nil), filepath.Base(archivePath))
	return os.WriteFile(archivePath+".sha256", []byte(content), 0o644)
}

func bundleOutputPath(version, target, arch string) string {
	return filepath.Join(releaseArchiveDirectory(version, target, arch), fmt.Sprintf("k8s-offline-bundle-%s-%s-%s.tar.gz", strings.TrimPrefix(version, "v"), target, arch))
}

// imageArchiveKubernetesVersion 读取包内实际控制平面镜像版本，避免仅凭文件名复用旧包。
func imageArchiveKubernetesVersion(archivePath string) (string, error) {
	file, err := os.Open(archivePath)
	if err != nil {
		return "", err
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		return "", err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	version := ""
	for {
		header, nextErr := tr.Next()
		if nextErr == io.EOF {
			break
		}
		if nextErr != nil {
			return "", nextErr
		}
		const prefix = "images-master/registry.k8s.io_kube-apiserver_"
		if !strings.HasPrefix(header.Name, prefix) || !strings.HasSuffix(header.Name, ".tar") {
			continue
		}
		found := strings.TrimSuffix(strings.TrimPrefix(header.Name, prefix), ".tar")
		if found == "" || (version != "" && version != found) {
			return "", fmt.Errorf("镜像包内 kube-apiserver 版本不唯一")
		}
		version = found
	}
	if version == "" {
		return "", fmt.Errorf("镜像包内没有 kube-apiserver")
	}
	return version, nil
}

// createTarGzipFiles 将若干文件按 basename 平铺写入一个整合包。
// createTarGzipFiles 把多个文件打包为 tar.gz（平铺，不保留目录层级）。
// path 中目录部分被忽略；需要带目录结构的成员（如 playbook/）用软链接到
// 临时平铺目录的方式不支持，因此 bundle 的目录成员由 addDirectoryMembers 处理。
func createTarGzipFiles(archivePath string, paths []string) error {
	if len(paths) == 0 {
		return fmt.Errorf("整合包文件列表为空")
	}
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
		return err
	}
	tmpPath := archivePath + ".tmp"
	file, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	var writeErr error
	for _, path := range paths {
		info, statErr := os.Stat(path)
		if statErr != nil || !info.Mode().IsRegular() {
			if statErr == nil {
				statErr = fmt.Errorf("不是普通文件")
			}
			writeErr = fmt.Errorf("读取整合包成员 %s 失败：%v", path, statErr)
			break
		}
		header, headerErr := tar.FileInfoHeader(info, "")
		if headerErr == nil {
			header.Name = filepath.Base(path)
			headerErr = tw.WriteHeader(header)
		}
		if headerErr != nil {
			writeErr = headerErr
			break
		}
		in, openErr := os.Open(path)
		if openErr != nil {
			writeErr = openErr
			break
		}
		_, copyErr := io.Copy(tw, in)
		closeErr := in.Close()
		if copyErr != nil || closeErr != nil {
			if copyErr == nil {
				copyErr = closeErr
			}
			writeErr = copyErr
			break
		}
	}
	if err := tw.Close(); writeErr == nil {
		writeErr = err
	}
	if err := gz.Close(); writeErr == nil {
		writeErr = err
	}
	if err := file.Close(); writeErr == nil {
		writeErr = err
	}
	if writeErr != nil {
		os.Remove(tmpPath)
		return writeErr
	}
	return os.Rename(tmpPath, archivePath)
}

// repackBundle 从现有整合包重建 bundle：解出单包 → 嵌入当前目录最新的
// k8s-offline-deploy.sh 与 playbook/ → 重新打包并生成 sha256。
// 用于脚本/playbook 修复后更新交付物，无需重新收集资源。
func repackBundle() error {
	// 定位现有 bundle
	entries, err := filepath.Glob(filepath.Join(archiveDirectory, "*", "k8s-offline-bundle-*.tar.gz"))
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return fmt.Errorf("未找到现有整合包（%s/*/k8s-offline-bundle-*.tar.gz），请先完成收集生成", archiveDirectory)
	}
	bundlePath := entries[0]
	fmt.Printf(">>> 找到现有整合包：%s\n", bundlePath)

	// 从文件名解析版本/目标/架构：k8s-offline-bundle-<ver>-<target>-<arch>.tar.gz
	base := filepath.Base(bundlePath)
	re := regexp.MustCompile(`^k8s-offline-bundle-(v?[0-9]+\.[0-9]+\.[0-9]+)-(.+)-(amd64|arm64)\.tar\.gz$`)
	m := re.FindStringSubmatch(base)
	if m == nil {
		return fmt.Errorf("无法从整合包文件名解析版本/目标/架构：%s", base)
	}
	version := "v" + strings.TrimPrefix(m[1], "v")
	target, arch := m[2], m[3]
	fmt.Printf(">>> 解析：Kubernetes %s，目标 %s，架构 %s\n", version, target, arch)

	// 解出单包到临时目录
	tmpDir, err := os.MkdirTemp("", "k8s-repack-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	if err := extractTarGz(bundlePath, tmpDir); err != nil {
		return fmt.Errorf("解压现有整合包失败：%v", err)
	}
	// 收集单包与 sha256（deploy.sh/playbook 旧副本丢弃，重建时嵌入最新版）
	var files []string
	for _, pattern := range []string{
		filepath.Join(tmpDir, "k8s-offline-packages-*.tar.gz"),
		filepath.Join(tmpDir, "k8s-accelerated-images-*.tar.gz"),
	} {
		matches, gerr := filepath.Glob(pattern)
		if gerr != nil {
			return gerr
		}
		if len(matches) != 1 {
			return fmt.Errorf("整合包内 %s 应有且只有 1 个，实际 %d 个", pattern, len(matches))
		}
		files = append(files, matches[0])
		files = append(files, matches[0]+".sha256")
	}
	// 前置检查：当前目录必须存在 deploy.sh 与 playbook（否则打出来还是缺东西）
	if _, serr := os.Stat("k8s-offline-deploy.sh"); serr != nil {
		return fmt.Errorf("当前目录缺少 k8s-offline-deploy.sh（应在本项目目录内运行 --repack）")
	}
	if _, perr := os.Stat("playbook"); perr != nil {
		return fmt.Errorf("当前目录缺少 playbook/ 目录（应在本项目目录内运行 --repack）")
	}

	archivePath := bundleOutputPath(version, target, arch)
	fmt.Println(">>> 重新打包（嵌入最新部署脚本与 playbook）……")
	if err := createBundleWithExtras(archivePath, files); err != nil {
		return fmt.Errorf("生成整合包失败：%v", err)
	}
	if err := writeSHA256(archivePath); err != nil {
		return fmt.Errorf("生成整合包 SHA256 失败：%v", err)
	}
	info, _ := os.Stat(archivePath)
	size := ""
	if info != nil {
		size = fmt.Sprintf("（%.2f GB）", float64(info.Size())/1024/1024/1024)
	}
	fmt.Printf(">>> 重新打包完成：%s%s\n", archivePath, size)
	return nil
}

// extractTarGz 解压 tar.gz 到目标目录。
func extractTarGz(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		header, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		clean := filepath.Clean(header.Name)
		if strings.HasPrefix(clean, "..") || filepath.IsAbs(clean) {
			return fmt.Errorf("归档内发现非法路径：%s", header.Name)
		}
		dst := filepath.Join(destDir, clean)
		switch header.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, os.FileMode(header.Mode&0o777)); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				return err
			}
			out, cerr := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(header.Mode&0o777))
			if cerr != nil {
				return cerr
			}
			if _, cerr = io.Copy(out, tr); cerr != nil {
				out.Close()
				return cerr
			}
			out.Close()
		default:
			// 软链等其他类型跳过（bundle 内无）
		}
	}
}

// maybeCreateBundle 在两类单包都就绪且实际版本一致时生成可复用整合包。
func maybeCreateBundle(version, target, arch string) (string, error) {
	packageOutDir, packageArchive := offlinePackageOutputPaths(&OfflinePackagePlan{
		Target: target, KubernetesVersion: version, Arch: arch,
	})
	imageOutDir, imageArchive := imageOutputPaths(version, target, arch)
	for _, path := range []string{packageArchive, imageArchive} {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("配套产物不是普通文件：%s", path)
		}
	}
	imageVersion, err := imageArchiveKubernetesVersion(imageArchive)
	if err != nil {
		return "", fmt.Errorf("读取配套镜像包失败：%v", err)
	}
	if imageVersion != version {
		return "", fmt.Errorf("安装包为 %s，配套镜像包实际为 %s，不生成整合包", version, imageVersion)
	}
	files := []string{packageArchive, packageArchive + ".sha256", imageArchive, imageArchive + ".sha256"}
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("整合包成员未就绪：%s", path)
		}
	}
	archivePath := bundleOutputPath(version, target, arch)
	if err := createBundleWithExtras(archivePath, files); err != nil {
		return "", fmt.Errorf("生成整合包失败：%v", err)
	}
	if err := writeSHA256(archivePath); err != nil {
		return "", fmt.Errorf("生成整合包 SHA256 失败：%v", err)
	}
	// 整合包及其校验文件确认落盘后，清理单独包和解压材料，
	// 版本归档目录只保留整合包 + .sha256 两个最终交付文件。
	cleanupSingleArchives(packageOutDir, packageArchive, imageOutDir, imageArchive)
	return archivePath, nil
}

// createBundleWithExtras 生成整合包：4 个平铺成员（两个单包及各自 sha256）
// 加部署固定内容——k8s-offline-deploy.sh 脚本和 playbook/ 目录（带目录结构）。
// playbook 版本变量在生成时已按本次 plan 预填（见 syncPlaybookVersions）。
func createBundleWithExtras(archivePath string, files []string) error {
	if err := os.MkdirAll(filepath.Dir(archivePath), 0o755); err != nil {
		return err
	}
	tmpPath := archivePath + ".tmp"
	file, err := os.Create(tmpPath)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(file)
	tw := tar.NewWriter(gz)
	var writeErr error
	// 1. 平铺成员（单包 + sha256）
	for _, path := range files {
		if writeErr = appendFlatFile(tw, path); writeErr != nil {
			break
		}
	}
	// 2. 部署脚本（平铺）
	if writeErr == nil {
		script := "k8s-offline-deploy.sh"
		if _, statErr := os.Stat(script); statErr == nil {
			writeErr = appendFlatFile(tw, script)
		} else {
			fmt.Fprintf(os.Stderr, ">>> 提示：未找到 %s，整合包不含部署脚本（请从项目目录分发）\n", script)
		}
	}
	// 3. playbook/ 目录（带目录结构）；打包前先把版本变量同步为本次实际值
	if writeErr == nil {
		if syncErr := syncPlaybookVersions(); syncErr != nil {
			fmt.Fprintf(os.Stderr, ">>> 警告：同步 playbook 版本变量失败：%v\n", syncErr)
		}
		writeErr = appendDirectory(tw, "playbook")
	}
	if err := tw.Close(); writeErr == nil {
		writeErr = err
	}
	if err := gz.Close(); writeErr == nil {
		writeErr = err
	}
	if err := file.Close(); writeErr == nil {
		writeErr = err
	}
	if writeErr != nil {
		os.Remove(tmpPath)
		return writeErr
	}
	return os.Rename(tmpPath, archivePath)
}

// appendFlatFile 向 tar 写入一个平铺成员（只取文件名）。
func appendFlatFile(tw *tar.Writer, path string) error {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		if err == nil {
			err = fmt.Errorf("不是普通文件")
		}
		return fmt.Errorf("读取整合包成员 %s 失败：%v", path, err)
	}
	header, err := tar.FileInfoHeader(info, "")
	if err == nil {
		header.Name = filepath.Base(path)
		err = tw.WriteHeader(header)
	}
	if err != nil {
		return err
	}
	in, openErr := os.Open(path)
	if openErr != nil {
		return openErr
	}
	_, copyErr := io.Copy(tw, in)
	closeErr := in.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

// appendDirectory 向 tar 递归写入目录（保留目录结构，root 为归档内顶层名）。

// syncPlaybookVersions 把 playbook/group_vars/all.yml 的版本变量同步为本次
// 离线包实际值（plan 优先，缺失时从生成状态读取），确保 bundle 内 playbook
// 与资源版本一致，上传后无需手工核对版本号。
// kube_proxy_mode / kubeadm_config_api_version 一并从 Jinja 表达式预填为字面量：
// 前者取用户在向导中的选择（空=按版本自动推荐），部署端 deploy.sh 会与
// offline-packages.yaml 严格核对，用户改了向导选择后 bundle 内 playbook 同步变化。
func syncPlaybookVersions() error {
	data, err := os.ReadFile("playbook/group_vars/all.yml")
	if err != nil {
		return fmt.Errorf("读取 playbook/group_vars/all.yml 失败：%v", err)
	}
	state, stateErr := loadGenerationState()
	if stateErr != nil || state == nil {
		return fmt.Errorf("读取生成状态失败：%v", stateErr)
	}
	replacements := map[string]string{
		"k8s_version":         state.KubernetesVersion,
		"k8s_minor":           versionMinorOf(state.KubernetesVersion),
		"containerd_version":  planComponentVersion("containerd_version"),
		"runc_version":        planComponentVersion("runc_version"),
		"cni_plugins_version": planComponentVersion("cni_plugins_version"),
		"nerdctl_version":     planComponentVersion("nerdctl_version"),
		"pause_version":       pauseImageVersion(),
	}
	// kube-proxy 模式：用户向导选择 > KUBE_PROXY_MODE 环境变量 > 按版本自动推荐。
	// 用 state（含向导选择）构造完整决策链，与 buildOfflinePackagePlan 同源。
	// kubeadm 配置 API 版本只跟 k8s 小版本走（v1.31+ v1beta4），与 kube-proxy 选择无关。
	if v, vErr := versionFromRaw(state.KubernetesVersion); vErr == nil {
		if mode, _, _, mErr := resolveKubeProxyPolicyState(state, v); mErr == nil && mode != "" {
			replacements["kube_proxy_mode"] = mode
		}
		replacements["kubeadm_config_api_version"] = kubeadmConfigAPIVersion(v)
	}
	content := string(data)
	for key, value := range replacements {
		if value == "" {
			continue
		}
		content = replaceTopLevelYAMLScalar(content, key, value)
	}
	if content == string(data) {
		return nil
	}
	return os.WriteFile("playbook/group_vars/all.yml", []byte(content), 0o644)
}

// replaceTopLevelYAMLScalar 替换顶层标量 key 的取值（保留行内注释对齐由原注释列起）。
func replaceTopLevelYAMLScalar(content, key, value string) string {
	lines := strings.Split(content, "\n")
	prefix := key + ":"
	for i, line := range lines {
		trimmed := strings.TrimRight(line, " \t")
		if strings.HasPrefix(trimmed, prefix+" ") {
			idx := strings.Index(line, "#")
			if idx < 0 {
				lines[i] = prefix + " " + value + " "
			} else {
				comment := line[idx:]
				lines[i] = prefix + " " + value + " " + comment
			}
			return strings.Join(lines, "\n")
		}
	}
	return content
}

// versionMinorOf 从 vX.Y.Z 提取 X.Y。
func versionMinorOf(raw string) string {
	matches := reFull.FindStringSubmatch(raw)
	if len(matches) != 4 {
		return ""
	}
	return matches[1] + "." + matches[2]
}

// planComponentVersion 从最近生成的 offline-packages.yaml 读取组件版本。
// yaml 位于版本归档目录下的解压目录内；不同版本目录里取修改时间最新的一份。
func planComponentVersion(key string) string {
	releaseRoot := filepath.Join(outputDirectory, "archives")
	entries, err := os.ReadDir(releaseRoot)
	if err != nil {
		return ""
	}
	var candidates []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pkgDir := filepath.Join(releaseRoot, entry.Name())
		inner, readErr := os.ReadDir(pkgDir)
		if readErr != nil {
			continue
		}
		for _, item := range inner {
			if item.IsDir() && strings.HasPrefix(item.Name(), "k8s-offline-packages-") {
				candidates = append(candidates, filepath.Join(pkgDir, item.Name(), "offline-packages.yaml"))
			}
		}
	}
	// bundle 生成后解压目录会被清理，此时找不到文件是正常的（沿用 playbook 现值）
	if len(candidates) == 0 {
		return ""
	}
	var newest string
	var newestTime time.Time
	for _, candidate := range candidates {
		if info, statErr := os.Stat(candidate); statErr == nil && (newest == "" || info.ModTime().After(newestTime)) {
			newest = candidate
			newestTime = info.ModTime()
		}
	}
	if newest == "" {
		return ""
	}
	data, err := os.ReadFile(newest)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, key+":") {
			return strings.TrimSpace(strings.TrimPrefix(line, key+":"))
		}
	}
	return ""
}

// pauseImageVersion 从加速镜像清单提取 pause 精确 tag（如 3.10.2）。
func pauseImageVersion() string {
	data, err := os.ReadFile(acceleratedImagesFile)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "registry.k8s.io/pause") {
			fields := strings.Fields(line)
			for _, field := range fields {
				if strings.Contains(field, "registry.k8s.io/pause:") {
					return field[strings.LastIndex(field, ":")+1:]
				}
			}
		}
	}
	return ""
}

func appendDirectory(tw *tar.Writer, root string) error {
	if info, err := os.Stat(root); err != nil {
		if os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, ">>> 提示：未找到 %s/，整合包不含 playbook（请随包分发）\n", root)
			return nil
		}
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s 不是目录", root)
	}
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == root {
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil {
			return statErr
		}
		header, headerErr := tar.FileInfoHeader(info, "")
		if headerErr != nil {
			return headerErr
		}
		header.Name = filepath.ToSlash(path)
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, openErr := os.Open(path)
		if openErr != nil {
			return openErr
		}
		_, copyErr := io.Copy(tw, in)
		closeErr := in.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

// cleanupSingleArchives 删除两个单独包、各自校验文件和解压材料目录；
// 清理失败只警告不报错——整合包已是完整交付物，残留不影响使用。
func cleanupSingleArchives(packageOutDir, packageArchive, imageOutDir, imageArchive string) {
	for _, path := range []string{
		packageArchive, packageArchive + ".sha256",
		imageArchive, imageArchive + ".sha256",
	} {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, ">>> 警告：清理单独包 %s 失败：%v\n", path, err)
		}
	}
	for _, dir := range []string{packageOutDir, imageOutDir} {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(os.Stderr, ">>> 警告：清理解压材料 %s 失败：%v\n", dir, err)
		}
	}
}

func reportBundle(version, target, arch string) {
	if version == "" || target == "" {
		fmt.Fprintln(os.Stderr, ">>> 尚未确定安装包版本或目标系统，本次不生成整合包")
		return
	}
	archivePath, err := maybeCreateBundle(version, target, arch)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, "警告："+err.Error()))
		return
	}
	if archivePath == "" {
		fmt.Fprintln(os.Stderr, ">>> 镜像包和安装包尚未同时就绪，本次不生成整合包")
		return
	}
	printUploadDeployHints(archivePath)
}

// printUploadDeployHints 输出上传部署四步提示（bundle 生成后统一走这里）。
func printUploadDeployHints(bundlePath string) {
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, ">>> 整合包已生成（含离线资源 + 部署脚本 + playbook，单独包和解压材料已自动清理）："+bundlePath))
	fmt.Fprintf(os.Stderr, ">>> 上传服务器需三个文件：整合包 %s + %s.sha256 + k8s-offline-deploy.sh\n", filepath.Base(bundlePath), filepath.Base(bundlePath))
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cBold, ">>> 上传部署步骤："))
	fmt.Fprintf(os.Stderr, "  1. 把三个文件（整合包、.sha256、k8s-offline-deploy.sh）放到客户控制机的同一目录（任意路径均可）\n")
	fmt.Fprintf(os.Stderr, "     整合包内含两个单包及 sha256、playbook/（site.yml、plays/、group_vars/all.yml——版本已按本次离线包预填），脚本会自动解出使用\n")
	fmt.Fprintf(os.Stderr, "  2. 第一次准备：在该目录执行 bash k8s-offline-deploy.sh（校验、解压、离线安装 Ansible、生成清单模板）\n")
	fmt.Fprintf(os.Stderr, "  3. 编辑 inventory.ini（真实 IP/主机名，删除 CHANGE_ME）；生产环境在 [k8s_cluster:vars] 设置普通 SSH 用户 ansible_user，无需开放 root 远程登录\n")
	fmt.Fprintf(os.Stderr, "     group_vars/all.yml 版本已预填，按需调整网段\n")
	fmt.Fprintf(os.Stderr, "  4. 正式部署：bash k8s-offline-deploy.sh --deploy（自动检查 SSH、root/sudo 提权、语法并执行 playbook）\n")
	fmt.Fprintf(os.Stderr, "     节点 sudo 需要密码时：bash k8s-offline-deploy.sh --deploy --ask-become-pass\n")
	fmt.Fprintf(os.Stderr, "     部署结束后在 master 上执行 kubectl --kubeconfig /etc/kubernetes/admin.conf get nodes -o wide 检查集群（普通 sudo 用户在命令前加 sudo）\n")
}

func runDocker(args ...string) error {
	cmd := exec.Command("docker", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker %s 执行失败：%w", strings.Join(args, " "), err)
	}
	return nil
}

func imageOutputPaths(version, target, arch string) (string, string) {
	// 解压材料和压缩包统一放在版本归档目录，与安装包、bundle 同处一个版本目录。
	outDir := filepath.Join(releaseArchiveDirectory(version, target, arch), "k8s-accelerated-images-linux-"+arch)
	archivePath := outDir + ".tar.gz"
	return outDir, archivePath
}

// dockerPullWithRetry 拉取镜像并自动重试。
// 镜像站（尤其 m.daocloud.io 回源 registry.k8s.io）在大层传输途中容易断流，
// 典型报错：short read: expected N bytes but got M: unexpected EOF。
// 共 4 次尝试（首次 + 3 次重试），重试间隔 5s → 15s → 30s。
func dockerPullWithRetry(image, platform string) error {
	backoffs := []time.Duration{5 * time.Second, 15 * time.Second, 30 * time.Second}
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if attempt > 0 {
			wait := backoffs[attempt-1]
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("    拉取失败，%s 后重试（第 %d/%d 次）：%v", wait, attempt, len(backoffs), lastErr)))
			time.Sleep(wait)
		}
		if err := runDocker("pull", "--platform", platform, image); err != nil {
			lastErr = err
			continue
		}
		if attempt > 0 {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, "    重试成功"))
		}
		return nil
	}
	return lastErr
}

// imageTarReady 判断某镜像的导出 tar 是否已完整落盘（断点续跑用）。
// master/node/all 三种范围对应的文件都必须存在且非空，才算完成。
func imageTarReady(stagingDir, scope, filename string) bool {
	var paths []string
	switch scope {
	case "master", "all":
		paths = append(paths, filepath.Join(stagingDir, "images-master", filename))
	}
	switch scope {
	case "node", "all":
		paths = append(paths, filepath.Join(stagingDir, "images-node", filename))
	}
	if len(paths) == 0 {
		return false
	}
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.Size() == 0 {
			return false
		}
	}
	return true
}

// pruneStagingTars 清理暂存目录里不属于本次镜像清单的残留文件（含中断留下的 .part）。
func pruneStagingTars(stagingDir string, images []AcceleratedImage) {
	expected := map[string]bool{}
	for _, image := range images {
		expected[strings.NewReplacer("/", "_", ":", "_", "@", "_").Replace(image.Original)+".tar"] = true
	}
	for _, scope := range []string{"master", "node"} {
		dir := filepath.Join(stagingDir, "images-"+scope)
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() {
				continue
			}
			if strings.HasSuffix(name, ".part") || !expected[name] {
				if err := os.Remove(filepath.Join(dir, name)); err != nil {
					fmt.Fprintf(os.Stderr, ">>> 警告：清理残留文件 %s 失败：%v\n", name, err)
				}
			}
		}
	}
}

func collectImagesWithDocker(images []AcceleratedImage, version, target, arch string) (string, error) {
	if arch != "amd64" && arch != "arm64" {
		return "", fmt.Errorf("下载架构只支持 amd64/arm64，收到：%s", arch)
	}
	if len(images) == 0 {
		return "", fmt.Errorf("没有需要下载的镜像")
	}
	if err := ensureDockerAvailable(); err != nil {
		return "", err
	}

	outDir, archivePath := imageOutputPaths(version, target, arch)
	stagingDir := outDir + ".tmp"
	// 断点续跑：不再开场清空暂存目录，上次已完整导出的 tar 直接复用；
	// 只有全部镜像成功后才整体改名为正式目录，失败时暂存目录原样保留供下次补拉。
	if err := os.MkdirAll(filepath.Join(stagingDir, "images-master"), 0o755); err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Join(stagingDir, "images-node"), 0o755); err != nil {
		return "", err
	}

	var failed []string
	done := 0
	for i, image := range images {
		filename := strings.NewReplacer("/", "_", ":", "_", "@", "_").Replace(image.Original) + ".tar"
		fmt.Printf(">>> [%d/%d] Docker 拉取 %s（linux/%s）\n", i+1, len(images), image.Accelerated, arch)

		if imageTarReady(stagingDir, image.Scope, filename) {
			fmt.Printf("    已存在完整导出文件，跳过：%s\n", filename)
			done++
			continue
		}

		// 单个镜像失败不中断整轮：继续拉后面的，最后统一汇总。
		recordFailure := func(err error) {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cRed, fmt.Sprintf("    失败：%s（%v）", image.Accelerated, err)))
			failed = append(failed, image.Accelerated)
		}

		if err := dockerPullWithRetry(image.Accelerated, "linux/"+arch); err != nil {
			recordFailure(err)
			continue
		}
		if err := runDocker("tag", image.Accelerated, image.Original); err != nil {
			recordFailure(err)
			continue
		}

		// 先写 .part 再改名，避免中途中断留下"看起来完整"的半截 tar 被续跑误判为已完成。
		save := func(scope string) (string, error) {
			final := filepath.Join(stagingDir, "images-"+scope, filename)
			part := final + ".part"
			fmt.Printf("    导出原始镜像名：%s → %s\n", image.Original, final)
			if err := runDocker("save", "-o", part, image.Original); err != nil {
				os.Remove(part)
				return "", err
			}
			if err := os.Rename(part, final); err != nil {
				os.Remove(part)
				return "", fmt.Errorf("导出文件落盘失败：%v", err)
			}
			return final, nil
		}

		switch image.Scope {
		case "master":
			if _, err := save("master"); err != nil {
				recordFailure(err)
				continue
			}
		case "node":
			if _, err := save("node"); err != nil {
				recordFailure(err)
				continue
			}
		case "all":
			masterPath, err := save("master")
			if err != nil {
				recordFailure(err)
				continue
			}
			nodePath := filepath.Join(stagingDir, "images-node", filename)
			nodePart := nodePath + ".part"
			if err := copyFile(masterPath, nodePart); err != nil {
				os.Remove(nodePart)
				recordFailure(err)
				continue
			}
			if err := os.Rename(nodePart, nodePath); err != nil {
				os.Remove(nodePart)
				recordFailure(fmt.Errorf("复制到 node 目录失败：%v", err))
				continue
			}
		default:
			return "", fmt.Errorf("未知节点范围：%s", image.Scope)
		}
		done++
	}

	if len(failed) > 0 {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> 本轮完成 %d/%d 个镜像，失败 %d 个：%s", done, len(images), len(failed), strings.Join(failed, "、"))))
		return "", fmt.Errorf("有 %d 个镜像未完成；已导出的文件保留在 %s，重新运行本步骤会自动跳过并只补拉失败的镜像", len(failed), stagingDir)
	}

	pruneStagingTars(stagingDir, images)

	if err := os.RemoveAll(outDir); err != nil {
		return "", err
	}
	if err := os.Rename(stagingDir, outDir); err != nil {
		return "", err
	}
	if err := createTarGzip(outDir, archivePath); err != nil {
		return "", fmt.Errorf("生成压缩包失败：%v", err)
	}
	if err := writeSHA256(archivePath); err != nil {
		return "", fmt.Errorf("生成 SHA256 失败：%v", err)
	}
	return archivePath, nil
}
func validateAccelerationArchitecture(provider, arch string) error {
	// 当前 UCloud 手动加速结果按实际验证仅可用于 AMD64；ARM64 必须在 API 检测和下载前阻止。
	if provider == "ucloud" && arch != "amd64" {
		return fmt.Errorf("UCloud 镜像加速当前仅支持 AMD64，本次选择为 %s；请改用 AMD64，或改用 DaoCloud 收集 %s 镜像", strings.ToUpper(arch), strings.ToUpper(arch))
	}
	return nil
}

func architectureForDownload(r *bufio.Reader) (string, error) {
	if arch := strings.ToLower(strings.TrimSpace(os.Getenv("TARGET_ARCH"))); arch == "amd64" || arch == "arm64" {
		return arch, nil
	}
	state, err := loadGenerationState()
	if err != nil {
		return "", err
	}
	if state != nil && (state.Arch == "amd64" || state.Arch == "arm64") {
		fmt.Fprintf(os.Stderr, ">>> 沿用上次生成清单的架构：%s\n", state.Arch)
		return state.Arch, nil
	}
	fmt.Fprintln(os.Stderr, ">>> 未找到上次生成状态中的架构，请补选一次；后续生成清单后会自动记录")
	return chooseArch(r)
}

func printAcceleratedImages(provider string, images []AcceleratedImage) {
	if len(images) == 0 {
		return
	}
	printGroupHeader(fmt.Sprintf("── 手动镜像加速任务（平台：%s，原始镜像 → 加速地址）────────────", provider))
	for _, img := range images {
		fmt.Printf("  %s\n", cOut(cCyan, "适用节点："+img.Scope))
		fmt.Printf("    原始：%s\n", cOut(cBlue, img.Original))
		fmt.Printf("    加速：%s\n", cOut(cGreen, img.Accelerated))
	}
	if provider == "daocloud" || provider == "ghproxy" {
		fmt.Printf("  %s\n", cOut(cYel, "无需手动创建加速任务，直接选择“2. 检测镜像”验证镜像及目标架构"))
	} else {
		fmt.Printf("  %s\n", cOut(cYel, "请先在对应平台控制台手动创建任务，再运行 go run k8s-offline-install.go 并选择“2. 检测镜像”检查就绪状态"))
	}
	fmt.Printf("  %s\n", cOut(cYel, "确认就绪后再次运行 go run k8s-offline-install.go，选择“2. 检测镜像”，检测通过后按提示使用本机 Docker 下载并打包"))
}

// ==================== UCloud GetImageTag 就绪检查 ====================
// 官方签名：按参数名升序拼接“参数名+参数值”，末尾追加 PrivateKey，计算 SHA1。
func ucloudSignature(params map[string]string, privateKey string) string {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteString(params[k])
	}
	b.WriteString(privateKey)
	sum := sha1.Sum([]byte(b.String()))
	return fmt.Sprintf("%x", sum)
}

func ucloudGetImageTag(cfg *UCloudConfig, accelerated string) (string, error) {
	imageWithTag := accelerated
	if i := strings.LastIndex(imageWithTag, "/"); i >= 0 {
		imageWithTag = imageWithTag[i+1:]
	}
	imageName, tagName := splitImageTag(imageWithTag)
	if imageName == "" || tagName == "" || strings.Contains(imageName, "@") {
		return "", fmt.Errorf("加速地址必须包含镜像名和 tag：%s", accelerated)
	}
	params := map[string]string{
		"Action":    "GetImageTag",
		"PublicKey": cfg.PublicKey,
		"RepoName":  cfg.TargetRepository,
		"ImageName": imageName,
		"TagName":   tagName,
	}
	if cfg.ProjectID != "" {
		params["ProjectId"] = cfg.ProjectID
	}
	params["Signature"] = ucloudSignature(params, cfg.PrivateKey)
	payload, err := json.Marshal(params)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequest(http.MethodPost, "https://api.ucloud.cn", bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("UCloud API HTTP %d", resp.StatusCode)
	}
	var result struct {
		RetCode    int    `json:"RetCode"`
		Action     string `json:"Action"`
		Message    string `json:"Message"`
		TotalCount int    `json:"TotalCount"`
		TagSet     []struct {
			TagName    string `json:"TagName"`
			Digest     string `json:"Digest"`
			UpdateTime string `json:"UpdateTime"`
		} `json:"TagSet"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", fmt.Errorf("解析 UCloud 响应失败：%v", err)
	}
	if result.RetCode != 0 {
		return "", fmt.Errorf("UCloud RetCode=%d：%s", result.RetCode, result.Message)
	}
	for _, tag := range result.TagSet {
		if tag.TagName == tagName {
			return tag.Digest, nil
		}
	}
	return "", fmt.Errorf("仓库 %s 中尚未找到镜像 %s:%s，加速任务可能仍在进行", cfg.TargetRepository, imageName, tagName)
}

func registryManifestURL(image string) (string, error) {
	slash := strings.Index(image, "/")
	if slash < 0 {
		return "", fmt.Errorf("镜像地址缺少仓库主机：%s", image)
	}
	host := image[:slash]
	name, tag := splitImageTag(image[slash+1:])
	if host == "" || name == "" || tag == "" || strings.Contains(name, "@") {
		return "", fmt.Errorf("镜像地址必须包含仓库、镜像名和 tag：%s", image)
	}
	return fmt.Sprintf("https://%s/v2/%s/manifests/%s", host, name, tag), nil
}

func registryAnonymousToken(client *http.Client, challenge string) (string, error) {
	if len(challenge) < 7 || !strings.EqualFold(challenge[:7], "bearer ") {
		return "", fmt.Errorf("Registry 不支持匿名 Bearer 认证")
	}
	params := map[string]string{}
	for _, part := range strings.Split(challenge[7:], ",") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok {
			params[strings.ToLower(key)] = strings.Trim(value, `"`)
		}
	}
	realm := params["realm"]
	if realm == "" {
		return "", fmt.Errorf("Registry 认证响应缺少 realm")
	}
	tokenURL, err := url.Parse(realm)
	if err != nil {
		return "", err
	}
	query := tokenURL.Query()
	if service := params["service"]; service != "" {
		query.Set("service", service)
	}
	if scope := params["scope"]; scope != "" {
		query.Set("scope", scope)
	}
	tokenURL.RawQuery = query.Encode()
	req, err := http.NewRequest(http.MethodGet, tokenURL.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("获取 Registry 匿名 token HTTP %d", resp.StatusCode)
	}
	var result struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}
	if result.Token != "" {
		return result.Token, nil
	}
	if result.AccessToken != "" {
		return result.AccessToken, nil
	}
	return "", fmt.Errorf("Registry token 响应缺少 token")
}

func checkRegistryManifestURL(manifestURL, arch string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, manifestURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", strings.Join([]string{
		"application/vnd.oci.image.index.v1+json",
		"application/vnd.docker.distribution.manifest.list.v2+json",
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.v2+json",
	}, ", "))
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		token, err := registryAnonymousToken(client, challenge)
		if err != nil {
			return "", err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err = client.Do(req)
		if err != nil {
			return "", err
		}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Registry manifest HTTP %d", resp.StatusCode)
	}
	var manifest struct {
		Architecture string `json:"architecture"`
		OS           string `json:"os"`
		Manifests    []struct {
			Digest   string `json:"digest"`
			Platform struct {
				Architecture string `json:"architecture"`
				OS           string `json:"os"`
			} `json:"platform"`
		} `json:"manifests"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil {
		return "", fmt.Errorf("解析 Registry manifest 失败：%v", err)
	}
	availableMap := map[string]bool{}
	for _, item := range manifest.Manifests {
		platform := item.Platform.OS + "/" + item.Platform.Architecture
		availableMap[platform] = true
		if item.Platform.OS == "linux" && item.Platform.Architecture == arch {
			if digest := resp.Header.Get("Docker-Content-Digest"); digest != "" {
				return digest, nil
			}
			return item.Digest, nil
		}
	}
	if manifest.OS == "linux" && manifest.Architecture == arch {
		return resp.Header.Get("Docker-Content-Digest"), nil
	}
	if manifest.OS != "" && manifest.Architecture != "" {
		availableMap[manifest.OS+"/"+manifest.Architecture] = true
	}
	if len(availableMap) == 0 {
		return "", fmt.Errorf("Registry manifest 未提供可用平台信息")
	}
	available := make([]string, 0, len(availableMap))
	for platform := range availableMap {
		available = append(available, platform)
	}
	sort.Strings(available)
	return "", fmt.Errorf("镜像不包含 linux/%s，实际平台：%s", arch, strings.Join(available, "、"))
}

func checkRegistryImageArchitecture(image, arch string) (string, error) {
	manifestURL, err := registryManifestURL(image)
	if err != nil {
		return "", err
	}
	return checkRegistryManifestURL(manifestURL, arch)
}

func checkAccelerationReadiness(provider string, cfg *UCloudConfig, images []AcceleratedImage, arch string) error {
	if provider == "" || len(images) == 0 {
		return fmt.Errorf("未启用镜像加速平台，无法执行就绪检查")
	}
	if provider != "daocloud" && provider != "ghproxy" && (provider != "ucloud" || cfg == nil) {
		return fmt.Errorf("平台 %s 尚未实现就绪检查", provider)
	}
	failed := 0
	for _, img := range images {
		var digest string
		var err error
		if provider == "daocloud" || provider == "ghproxy" {
			// 前缀代理类加速（daocloud/gh-proxy）：Registry API 直接可用，同一套检测逻辑
			digest, err = checkRegistryImageArchitecture(img.Accelerated, arch)
		} else {
			digest, err = ucloudGetImageTag(cfg, img.Accelerated)
		}
		if err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cRed, fmt.Sprintf(">>> 未就绪：%s（%v）", img.Accelerated, err)))
			continue
		}
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已就绪：%s → %s（linux/%s，digest：%s）", img.Original, img.Accelerated, arch, digest)))
	}
	if failed > 0 {
		return fmt.Errorf("共 %d/%d 个镜像未就绪或检查失败", failed, len(images))
	}
	return nil
}

// ==================== Markdown 文件输出 ====================
// mdFilePath 输出到统一产物目录，确保直接 go run 时也能找到生成的文件（每次运行覆盖）。
func mdFilePath() string {
	return filepath.Join(cwd(), markdownManifestFile)
}

// writeMarkdown 把本次清单写成 Markdown 文件（每次覆盖同一文件）。
// 内容为标准 Markdown（表格 + 代码块），与终端输出信息一致但格式独立，
// 复制区用 ``` 代码块包裹，在 md 阅读器里也能一键复制
// state 携带用户选择的 kube-proxy 模式（可为 nil：只看版本自动推荐）。
func writeMarkdown(v *Version, arch string, k8s []ImageEntry, plugin *PluginResult, provider string, acceleratedImages []AcceleratedImage, state *GenerationState) (string, error) {
	proxyMode, proxyReason, _, err := resolveKubeProxyPolicyState(state, v)
	if err != nil {
		return "", err
	}
	mOnly, nOnly, both := classifyImages(k8s, plugin)
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	w("# k8s %s 离线安装镜像清单\n\n", v.Raw)
	w("- **架构**：linux/%s\n", arch)
	w("- **网络插件**：%s %s\n", plugin.Name, plugin.Version)
	w("- **kube-proxy 生效模式**：%s\n", proxyMode)
	w("- **模式选择依据**：%s\n", proxyReason)
	w("- **kubeadm 配置 API**：%s\n", kubeadmConfigAPIVersion(v))
	w("- **生成时间**：%s\n", time.Now().Format("2006-01-02 15:04"))
	w("- **兼容性**：%s\n\n", plugin.Note)
	if v.Minor <= eolMaxMinor {
		w("> ⚠️ 提示：k8s 1.%d 上游已停止维护（EOL），生产环境建议使用维护中的分支\n\n", v.Minor)
	}

	w("## 下载内容总览\n\n")
	w("镜像 %d 个：仅 master %d 个 ｜ 仅 node %d 个 ｜ master 和 node 都需要 %d 个\n\n",
		len(mOnly)+len(nOnly)+len(both), len(mOnly), len(nOnly), len(both))
	w("文件 %d 个：网络插件部署清单（在 master 上 kubectl apply 部署）\n\n", len(plugin.Files))

	w("## 镜像明细\n\n")
	mdTable := func(title string, entries []ImageEntry) {
		w("### %s\n\n", title)
		w("| 组件 | 镜像（含版本 tag） | 用途 |\n")
		w("|---|---|---|\n")
		for _, e := range entries {
			w("| %s | `%s` | %s |\n", e.Component, e.Image, e.Usage)
		}
		w("\n")
	}
	var ctrl, nodeAll []ImageEntry
	for _, e := range k8s {
		if e.MasterOnly {
			ctrl = append(ctrl, e)
		} else {
			nodeAll = append(nodeAll, e)
		}
	}
	mdTable("控制平面镜像（仅 master）", ctrl)
	mdTable("全节点镜像（master + 所有 node）", nodeAll)
	mdTable(fmt.Sprintf("网络插件镜像（%s %s，master 和 node 都要）", plugin.Name, plugin.Version), plugin.Images)

	w("## 需要下载的文件\n\n")
	if len(plugin.Files) == 0 {
		w("（无）\n\n")
	} else {
		w("| 文件 | 地址 | 用途 | 适用节点 |\n")
		w("|---|---|---|---|\n")
		for _, f := range plugin.Files {
			fn := f.URL
			if i := strings.LastIndex(fn, "/"); i >= 0 {
				fn = fn[i+1:]
			}
			w("| %s | %s | %s | %s |\n", fn, f.URL, f.Desc, f.ApplyOn)
		}
		w("\n")
	}

	w("## 一键复制汇总区\n\n")
	copySec := func(title string, imgs []string, emptyNote string) {
		w("### %s\n\n", title)
		if len(imgs) == 0 {
			w("%s\n\n", emptyNote)
			return
		}
		w("```\n")
		for _, img := range imgs {
			w("%s\n", img)
		}
		w("```\n\n")
	}
	copySec("[1] master 节点需要下载的镜像", mOnly, "（无）")
	copySec("[2] node 节点需要下载的镜像", nOnly, "（无：当前清单中没有仅 node 节点需要的镜像）")
	copySec("[3] master 和 node 都需要下载的镜像", both, "（无）")

	w("### [4] 需要下载的文件\n\n")
	fileCnt := 0
	for _, scope := range []struct{ key, note string }{
		{"master", "下载后在 master 上 kubectl apply 部署"},
		{"node", "下载后在各 node 节点上使用"},
	} {
		var urls []string
		for _, f := range plugin.Files {
			if f.ApplyOn == scope.key {
				urls = append(urls, f.URL)
			}
		}
		if len(urls) == 0 {
			continue
		}
		w("%s 节点：%s\n\n", scope.key, scope.note)
		w("```\n")
		for _, u := range urls {
			w("%s\n", u)
		}
		w("```\n\n")
		fileCnt += len(urls)
	}
	if fileCnt == 0 {
		w("（无）\n\n")
	}

	if len(acceleratedImages) > 0 {
		w("## 手动镜像加速任务\n\n")
		if provider == "daocloud" || provider == "ghproxy" {
			w("启用平台：`%s`。前缀代理类加速，无需手动创建加速任务；运行 `go run k8s-offline-install.go` 并选择 **2. 检测镜像**（读取 `output/manifests/accelerated-images.tsv`），程序会逐个验证 manifest 和目标架构；检测通过后按提示使用本机 Docker 下载并打包。\n\n", provider)
		} else {
			w("启用平台：`%s`。请在对应平台控制台按下面的对应关系手动创建任务，再运行 `go run k8s-offline-install.go` 并选择 **2. 检测镜像**（读取 `output/manifests/accelerated-images.tsv`）；检测通过后按提示使用本机 Docker 下载并打包。\n\n", provider)
		}
		w("| 适用节点 | 原始镜像 | 加速地址 |\n")
		w("|---|---|---|\n")
		for _, img := range acceleratedImages {
			w("| %s | `%s` | `%s` |\n", img.Scope, img.Original, img.Accelerated)
		}
		w("\n")
	}

	w("## 使用提示\n\n")
	w("1. 本清单镜像均为多架构 manifest list，下载时按目标架构指定平台：\n\n   ```\n   docker pull --platform linux/%s <镜像>\n   ```\n\n", arch)
	w("2. 离线导入：必须 `ctr -n k8s.io images import`（kubelet 只查 k8s.io 命名空间）\n")
	w("3. pod 网段：flannel 改 kube-flannel.yml 的 Network；calico 取消 CALICO_IPV4POOL_CIDR 注释改成 pod_cidr\n")
	w("4. 选择 2 检测并下载镜像；选择 3 下载安装包；两类压缩包共同用于 Ansible 离线安装\n")
	if proxyMode == "nftables" {
		w("5. nftables 模式要求所有节点 Linux 内核 >= 5.13、nft >= 1.0.1；配套 playbook 会在 init 前检查\n")
	}

	path := mdFilePath()
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return path, err
	}
	return path, nil
}

// ==================== 主流程 ====================
// existingImageArchiveVersion 读取已解压镜像目录中的 kube-apiserver 版本，用于识别旧版本残留。
func existingImageArchiveVersion(outDir string) string {
	matches, _ := filepath.Glob(filepath.Join(outDir, "images-master", "registry.k8s.io_kube-apiserver_*.tar"))
	if len(matches) == 0 {
		return ""
	}
	name := filepath.Base(matches[0])
	return strings.TrimSuffix(strings.TrimPrefix(name, "registry.k8s.io_kube-apiserver_"), ".tar")
}

// runImageCollection 检测镜像就绪并用 Docker 下载打包，随后尝试生成整合包。
// 供安装包下载完成后自动接力（一次运行完成全部收集）和主菜单选项 2 单独补下载复用。
func runImageCollection(r *bufio.Reader, provider, arch, version, target string) error {
	if provider == "" {
		return fmt.Errorf("未启用镜像加速平台，无法执行就绪检查")
	}
	_, cfg, err := loadAccelerationConfig(provider)
	if err != nil {
		return err
	}
	if err := validateAccelerationArchitecture(provider, arch); err != nil {
		return err
	}
	images, err := readAcceleratedImages(acceleratedImagesFile)
	if err != nil {
		return err
	}
	// TSV 是清单生成时的产物：换加速源后（如 daocloud→ghproxy）里面的前缀还是旧平台的，
	// 按本次选择的 provider 重新映射并回写 TSV，避免拿旧地址做就绪检测/下载
	if remapped, changed, rerr := remapAcceleratedImages(provider, cfg, images); rerr != nil {
		return rerr
	} else if changed {
		images = remapped
		if _, werr := writeAcceleratedImages(images); werr != nil {
			return werr
		}
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, ">>> 检测到加速源已切换，已按新平台重新映射并更新 TSV"))
	}
	fmt.Fprintf(os.Stderr, ">>> 从 %s 读取到 %d 个待检查镜像，目标架构：%s\n", acceleratedImagesFile, len(images), arch)
	if err := checkAccelerationReadiness(provider, cfg, images, arch); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, ">>> 全部加速镜像均已通过平台就绪检查"))
	outDir, expectedArchive := imageOutputPaths(version, target, arch)
	overwritePaths := []string{outDir, expectedArchive, expectedArchive + ".sha256"}
	expectedBundle := bundleOutputPath(version, target, arch)
	overwritePaths = append(overwritePaths, expectedBundle, expectedBundle+".sha256")
	// 解压目录里如果是旧版本的镜像残留，明确说明必须覆盖，否则会一直复用错误版本。
	if oldVersion := existingImageArchiveVersion(outDir); oldVersion != "" && oldVersion != version {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("警告：解压目录中是 %s 的旧镜像，与本次 %s 不一致，无法复用", oldVersion, version)))
	}
	proceed, err := confirmOverwriteExisting(r, "镜像产物", overwritePaths...)
	if err != nil || !proceed {
		if err == nil {
			fmt.Fprintf(os.Stderr, ">>> 已保留现有镜像产物；本次未生成镜像包%s", func() string {
				if oldVersion := existingImageArchiveVersion(outDir); oldVersion != "" && oldVersion != version {
					return "，且现有镜像是旧版本 " + oldVersion + "，与安装包不匹配\n>>> 后续整合包不会生成；请重新运行并选择 y 覆盖旧镜像\n"
				}
				return "\n"
			}())
		}
		return err
	}
	archivePath, err := collectImagesWithDocker(images, version, target, arch)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 镜像下载打包完成：%s", archivePath)))
	fmt.Fprintf(os.Stderr, ">>> SHA256 校验文件：%s.sha256\n", archivePath)
	reportBundle(version, target, arch)
	return nil
}

func chooseExistingStateAction(r *bufio.Reader) (int, error) {
	fmt.Println(cOut(cBold, "检测到已有资源清单，请选择："))
	fmt.Printf("  %s 修改配置（重新选择架构、版本、插件和加速源）\n", cOut(cGreen, "1."))
	fmt.Printf("  %s 沿用上次配置并继续\n", cOut(cGreen, "2."))
	fmt.Printf("  %s 返回主菜单\n", cOut(cGreen, "3."))
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, "请输入序号（回车默认 1，也可输入 b 返回主菜单）: "))
		if isBackInput(in) || in == "3" {
			return 3, nil
		}
		switch in {
		case "", "1":
			return 1, nil
		case "2":
			return 2, nil
		}
		if attempt < maxRetries {
			fmt.Fprintln(os.Stderr, cErr(cYel, "输入无效，请选择 1、2 或 3"))
		}
	}
	return 0, fmt.Errorf("已有配置操作选择连续失败")
}

func versionFromRaw(raw string) (*Version, error) {
	matches := reFull.FindStringSubmatch(raw)
	if len(matches) != 4 {
		return nil, fmt.Errorf("Kubernetes 版本无效：%s", raw)
	}
	return &Version{Major: atoi(matches[1]), Minor: atoi(matches[2]), Patch: atoi(matches[3]), Raw: raw}, nil
}

func configurationFromState(state *GenerationState) (string, *Version, Plugin, string, error) {
	if state == nil {
		return "", nil, nil, "", fmt.Errorf("没有可沿用的配置")
	}
	v, err := versionFromRaw(state.KubernetesVersion)
	if err != nil {
		return "", nil, nil, "", err
	}
	for _, plugin := range pluginRegistry {
		if plugin.Name() == state.Plugin {
			return state.Arch, v, plugin, state.AccelerationProvider, nil
		}
	}
	return "", nil, nil, "", fmt.Errorf("上次状态中的插件 %s 不受支持", state.Plugin)
}

func runCheckFlow(r *bufio.Reader) error {
	lastState, err := loadGenerationState()
	if err != nil {
		return err
	}
	// 全新环境（从未生成清单）直接选 2 时 lastState 为 nil：
	// 没有版本/架构/TSV 可依据，继续走只会在后面 nil 解引用 panic（实测踩坑）。
	if lastState == nil || lastState.KubernetesVersion == "" {
		return fmt.Errorf("未找到已生成的资源清单，请先选择 1 新获取资源（生成清单与镜像映射后才能检测/下载镜像）")
	}
	// 先确定架构再选加速源：UCloud 仅支持 AMD64，ARM64 下必须从菜单隐藏，
	// 因此选源前就要知道本次下载的目标架构。
	arch, err := architectureForDownload(r)
	if err != nil {
		return err
	}
	preferred := ""
	if lastState != nil {
		preferred = lastState.AccelerationProvider
	}
	provider, err := chooseAccelerationProvider(r, preferred, arch)
	if err != nil {
		return err
	}
	return runImageCollection(r, provider, arch, lastState.KubernetesVersion, lastState.PackageTarget)
}

func runNewResourceFlow(r *bufio.Reader) error {
	lastState, err := loadGenerationState()
	if err != nil {
		return err
	}
	reuseLast := false
	if lastState != nil {
		fmt.Fprintf(os.Stderr, ">>> 上次已生成：K8s %s，架构 %s，插件 %s %s，时间 %s\n",
			lastState.KubernetesVersion, lastState.Arch, lastState.Plugin, lastState.PluginVersion, lastState.GeneratedAt)
		choice, err := chooseExistingStateAction(r)
		if err != nil {
			return err
		}
		if choice == 3 {
			return errNavigateBack
		}
		reuseLast = choice == 2
	}

	var arch string
	var v *Version
	var plugin Plugin
	var provider string
	kubeProxyMode := "" // 用户对 kube-proxy 模式的显式选择；空 = 未选，走自动推荐
	if reuseLast {
		arch, v, plugin, provider, err = configurationFromState(lastState)
		if err != nil {
			return err
		}
		// 沿用配置同样受 UCloud 仅 AMD64 约束：上次选了 ucloud、本次架构是 ARM64
		// 时不能原样复用（否则在后续架构校验报错），自动回退 DaoCloud 并提示。
		if provider == "ucloud" && arch == "arm64" {
			provider = "daocloud"
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, ">>> 上次加速源为 UCloud（仅支持 AMD64），本次架构 ARM64，已自动改用 DaoCloud"))
		}
		// 沿用上次选过的 kube-proxy 模式（没选过则留空走自动推荐）
		if lastState.KubeProxyMode == "iptables" || lastState.KubeProxyMode == "nftables" {
			kubeProxyMode = lastState.KubeProxyMode
		}
		proxyHint := kubeProxyMode
		if proxyHint == "" {
			proxyHint, _, _ = kubeProxyPolicy(v)
			proxyHint = proxyHint + "（自动推荐）"
		}
		fmt.Fprintf(os.Stderr, ">>> 沿用上次配置：linux/%s，K8s %s，插件 %s，加速源 %s，kube-proxy %s\n", arch, v.Raw, plugin.Name(), provider, proxyHint)
	} else {
		step := 0 // 0=架构，1=版本，2=kube-proxy 模式，3=插件，4=加速源
		for step < 5 {
			switch step {
			case 0:
				arch, err = chooseArch(r)
				if err == errNavigateBack {
					return err
				}
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已选择架构：linux/%s", arch)))
			case 1:
				v, err = inputVersion(r, arch)
				if err == errNavigateBack {
					step--
					continue
				}
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已确认版本：%s", v.Raw)))
			case 2:
				kubeProxyMode, err = chooseKubeProxyMode(r, v)
				if err == errNavigateBack {
					step--
					continue
				}
				if err != nil {
					return err
				}
				advMode, _, _ := kubeProxyPolicy(v)
				if kubeProxyMode != advMode {
					fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已选择 kube-proxy 模式：%s（自动推荐为 %s，按用户选择执行）", kubeProxyMode, advMode)))
				} else {
					fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已选择 kube-proxy 模式：%s", kubeProxyMode)))
				}
			case 3:
				plugin, err = choosePlugin(r)
				if err == errNavigateBack {
					step--
					continue
				}
				if err != nil {
					return err
				}
				fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已选择插件：%s", plugin.Name())))
			case 4:
				preferredProvider := ""
				if lastState != nil {
					preferredProvider = lastState.AccelerationProvider
				}
				provider, err = chooseAccelerationProvider(r, preferredProvider, arch)
				if err == errNavigateBack {
					step--
					continue
				}
				if err != nil {
					return err
				}
			}
			step++
		}
	}

	// 把用户选择（或清空后的自动推荐）落进本次 state，供安装包计划、
	// playbook 预填和下次"沿用配置"读取
	state := &GenerationState{
		Arch: arch, KubernetesVersion: v.Raw, KubeProxyMode: kubeProxyMode,
	}
	if lastState != nil {
		state.PackageTarget = lastState.PackageTarget
	}

	if _, _, _, err := resolveKubeProxyPolicyState(state, v); err != nil {
		return err
	}
	provider, ucloudCfg, err := loadAccelerationConfig(provider)
	if err != nil {
		return err
	}
	if err := validateAccelerationArchitecture(provider, arch); err != nil {
		return err
	}
	if sameGeneration(lastState, arch, v.Raw, plugin.Name(), provider) &&
		(state == nil || lastState == nil || state.KubeProxyMode == lastState.KubeProxyMode) &&
		generationOutputsExist(provider) {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, ">>> 本次输入与上次一致，现有清单和映射均存在，跳过重新生成"))
		res, err := pluginResultFromState(lastState)
		if err != nil {
			return err
		}
		return offerOfflinePackageDownload(r, v, arch, res, lastState.PackageTarget, state)
	}
	if lastState != nil {
		fmt.Fprintf(os.Stderr, ">>> 本次输入或所需产物与上次不同，沿用本次输入重新生成\n")
	}

	k8s, err := k8sImageList(v)
	if err != nil {
		return err
	}
	res, err := plugin.Resolve(v, arch)
	if err != nil {
		return err
	}
	acceleratedImages, err := buildAcceleratedImages(provider, ucloudCfg, k8s, res)
	if err != nil {
		return err
	}
	if len(acceleratedImages) > 0 {
		if _, err := writeAcceleratedImages(acceleratedImages); err != nil {
			return fmt.Errorf("写入镜像加速映射失败：%v", err)
		}
	}

	printResult(v, arch, k8s, res, state)
	printAcceleratedImages(provider, acceleratedImages)
	if len(acceleratedImages) > 0 {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, ">>> 已保存手动镜像加速映射："+acceleratedImagesFile))
	}

	if path, err := writeMarkdown(v, arch, k8s, res, provider, acceleratedImages, state); err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> Markdown 写入失败（%v）", err)))
	} else {
		if rel, relErr := filepath.Rel(cwd(), path); relErr == nil && !strings.HasPrefix(rel, "../") {
			path = rel
		}
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已保存 Markdown：%s（每次运行覆盖）", path)))
		state := &GenerationState{
			Arch: arch, KubernetesVersion: v.Raw, Plugin: res.Name, PluginVersion: res.Version,
			PluginManifest: res.ManifestURL, AccelerationProvider: provider,
			KubeProxyMode: kubeProxyMode,
			GeneratedAt:   time.Now().Format(time.RFC3339),
		}
		if lastState != nil {
			state.PackageTarget = lastState.PackageTarget
		}
		if err := saveGenerationState(state); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> 保存生成状态失败：%v", err)))
		}
	}
	// 传内存 state（而非重新读盘）：writeMarkdown 失败时磁盘还是旧 state，
	// 本次向导刚选的 kube-proxy 模式只有内存里有
	return offerOfflinePackageDownload(r, v, arch, res, lastStatePackageTarget(lastState), state)
}

func main() {
	checkAcceleration := flag.Bool("check-acceleration", false, "兼容参数：直接检测加速镜像；通常无需参数，运行后选择 2 即可")
	repack := flag.Bool("repack", false, "重新打包整合包：从现有 bundle 解出单包，嵌入当前目录最新的 k8s-offline-deploy.sh 与 playbook/（用于脚本/playbook 修复后无需重新收集资源）")
	flag.Parse()
	initColor()
	for _, dir := range []string{archiveDirectory, manifestDirectory} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cRed, fmt.Sprintf("创建产物目录 %s 失败：%v", dir, err)))
			os.Exit(1)
		}
	}
	r := bufio.NewReader(os.Stdin)
	if *repack {
		if err := repackBundle(); err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cRed, fmt.Sprintf("重新打包失败：%v", err)))
			os.Exit(1)
		}
		return
	}
	for {
		action := 1
		if *checkAcceleration {
			action = 2
		} else {
			action = chooseAction(r)
		}
		var err error
		switch action {
		case 1:
			err = runNewResourceFlow(r)
		case 2:
			err = runCheckFlow(r)
		case 3:
			err = runOfflinePackageCollection(r)
		default:
			return
		}
		if errors.Is(err, errNavigateBack) && !*checkAcceleration {
			fmt.Println(">>> 已返回主菜单，已有清单和离线包未被修改。")
			continue
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cRed, fmt.Sprintf("错误：%v", err)))
			os.Exit(1)
		}
		return
	}
}

func lastStatePackageTarget(state *GenerationState) string {
	if state == nil {
		return ""
	}
	return state.PackageTarget
}

// cwd 返回当前工作目录（失败时返回空串，Rel 会走兜底显示原路径）
func cwd() string {
	d, err := os.Getwd()
	if err != nil {
		return ""
	}
	return d
}
