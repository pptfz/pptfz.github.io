// ============================================================
// k8s-offline-install 交互式版 —— 离线安装镜像清单生成器
// 只生成并打印清单，不下载镜像、不执行安装
//
// 交互流程：选择架构(arm/amd) → 输入 k8s 版本 → 选择网络插件 → 输出清单
//
// 彩色输出：终端（TTY）自动 ANSI 着色；管道/重定向时自动退化为纯文本，
// 避免重定向到文件出现转义乱码；设置 NO_COLOR 环境变量亦可强制禁色
//
// 版本校验（失败给明确原因，最多重试 3 次，超过退出）：
//   1. 格式：vX.Y.Z / X.Y.Z（完整版本）或 vX.Y / X.Y（minor，自动解析最新补丁号）
//   2. 最低支持版本：1.25（低于拒绝）
//   3. 官方存在性：查询 dl.k8s.io 官方发布源（1.2999 这类不存在的版本直接报错）
//
// 插件扩展方式（接口注册表，不写死映射）：
//   新增插件 = 实现 Plugin 接口 + 在 pluginRegistry 中注册一行
//   镜像清单不在代码里写死：运行时从插件官方部署清单实时提取 image 字段
//
// k8s 镜像数据：运行时抓取该精确版本 git tag 的 kubeadm constants.go，
// 解析 etcd/coredns/pause 官方常量（随版本动态对应，官方数据源）
// ============================================================
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// ==================== 版本策略 ====================
const (
	minSupportedMinor  = 25 // 最低支持版本：1.25
	eolMaxMinor        = 34 // 1.25~1.34 上游已停止维护
	maintainedMinMinor = 35 // 当前官方维护分支起点
	maintainedMaxMinor = 37 // 当前官方维护分支终点（本工具已验证上限）
	maxRetries         = 3  // 输入校验失败最多重试次数
)

var (
	reFull  = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)$`)
	reMinor = regexp.MustCompile(`^v?(\d+)\.(\d+)$`)
	reTag   = regexp.MustCompile(`(?m)^\s*image:\s*([^\s"']+)`)
	reANSI  = regexp.MustCompile(`\033\[[0-9;]*m`) // 匹配 ANSI 颜色转义序列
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

// ==================== 插件接口（可扩展注册表）====================
// 新增插件：实现以下接口 + 在 pluginRegistry 注册一行即可，选项列表/镜像映射自动生效
type Plugin interface {
	Name() string                                     // 选项名（用户输入用）
	Desc() string                                     // 展示用一句话说明
	Resolve(v *Version, arch string) (*PluginResult, error) // 按版本解析镜像清单
}

var pluginRegistry = []Plugin{
	flannelPlugin{},
	calicoPlugin{},
}

// ==================== HTTP 工具（带重试，适配不稳定网络）====================
func httpGet(url string, timeout time.Duration, maxAttempts int) ([]byte, error) {
	var lastErr error
	client := &http.Client{Timeout: timeout}
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if attempt > 1 {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> 请求重试（第 %d/%d 次）：%s", attempt, maxAttempts, url)))
			time.Sleep(2 * time.Second)
		}
		resp, err := client.Get(url)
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
	client := &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err2 := client.Head("https://github.com/" + repo + "/releases/latest")
	if err2 == nil {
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

// 从插件官方部署清单实时提取全部 image 字段（任何版本的镜像命名都以清单为准）
func manifestImages(url string) ([]string, error) {
	body, err := httpGet(url, 90*time.Second, 3)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var images []string
	for _, m := range reTag.FindAllStringSubmatch(string(body), -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			images = append(images, m[1])
		}
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("清单中未提取到任何 image 字段")
	}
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
func (flannelPlugin) Desc() string { return "简单可靠的 L3 网络插件（VXLAN），官方清单要求 k8s >= 1.17" }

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
	inList := false
	for _, m := range re.FindAllStringSubmatch(segment, -1) {
		n := atoi(m[1])
		if n >= minSupportedMinor && n <= maintainedMaxMinor+3 && !seen[n] { // 过滤正文里无关的 1.x 引用
			seen[n] = true
			tested = append(tested, fmt.Sprintf("1.%d", n))
		}
	}
	_ = inList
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

// chooseArch 选择架构：arm/amd（兼容 arm64/amd64/aarch64/x86_64 写法），同样最多重试 3 次
func chooseArch(r *bufio.Reader) string {
	valid := map[string]string{
		"arm": "arm64", "arm64": "arm64", "aarch64": "arm64", "1": "arm64",
		"amd": "amd64", "amd64": "amd64", "x86_64": "amd64", "x86": "amd64", "2": "amd64",
	}
	label := "请选择目标机器架构 [arm/amd]（1=arm64, 2=amd64）: "
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, label))
		if in == "" {
			in = "amd" // 回车默认 amd64
		}
		if arch, ok := valid[in]; ok {
			return arch
		}
		if attempt < maxRetries {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("输入无效（架构只支持 arm/amd），请重新输入（还可重试 %d 次）", maxRetries-attempt)))
		}
	}
	fmt.Fprintln(os.Stderr, cErr(cRed, "错误：架构选择连续失败，退出。"))
	os.Exit(1)
	return ""
}

// inputVersion 版本输入：格式/最低版本/官方存在性三重校验，最多重试 3 次
func inputVersion(r *bufio.Reader, arch string) *Version {
	label := "请输入要安装的 Kubernetes 版本（如 v1.37.4，或 1.37 自动解析最新补丁号）: "
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := promptLine(r, label)
		if in == "" {
			fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("输入为空，请重新输入（还可重试 %d 次）", maxRetries-attempt)))
			continue
		}
		v, err := parseVersion(in, arch)
		if err == nil {
			return v
		}
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf("版本校验失败：%v", err)))
		if attempt < maxRetries {
			fmt.Fprintf(os.Stderr, "%s\n\n", cErr(cYel, fmt.Sprintf("请重新输入（还可重试 %d 次）", maxRetries-attempt)))
		}
	}
	fmt.Fprintln(os.Stderr, cErr(cRed, "错误：版本输入连续失败，退出。"))
	os.Exit(1)
	return nil
}

// choosePlugin 插件选择：注册表动态生成选项（新增插件自动出现在提示里），回车默认第一个
func choosePlugin(r *bufio.Reader) Plugin {
	fmt.Printf("%s\n", cOut(cBold, "请选择网络插件："))
	for i, p := range pluginRegistry {
		fmt.Printf("  %s %-8s %s\n", cOut(cGreen, fmt.Sprintf("%d.", i+1)), cOut(cCyan, p.Name()), p.Desc())
	}
	label := fmt.Sprintf("输入插件名或序号（回车默认 %s）: ", pluginRegistry[0].Name())
	for attempt := 0; attempt <= maxRetries; attempt++ {
		in := strings.ToLower(promptLine(r, label))
		if in == "" {
			return pluginRegistry[0]
		}
		for i, p := range pluginRegistry {
			if in == p.Name() || in == fmt.Sprintf("%d", i+1) {
				return p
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
	fmt.Fprintln(os.Stderr, cErr(cRed, "错误：插件选择连续失败，退出。"))
	os.Exit(1)
	return nil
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

func printResult(v *Version, arch string, k8s []ImageEntry, plugin *PluginResult) {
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
	fmt.Printf("       %s\n", cOut(cGray, "ctr images pull --platform linux/"+arch+" <镜像>"))
	fmt.Printf(" %s\n", cOut(cGray, "2. 离线导入：必须 ctr -n k8s.io images import（kubelet 只查 k8s.io 命名空间）"))
	fmt.Printf(" %s\n", cOut(cGray, "3. pod 网段：flannel 改 kube-flannel.yml 的 Network；calico 取消 CALICO_IPV4POOL_CIDR 注释改成 pod_cidr"))
	fmt.Printf(" %s\n", cOut(cGray, "4. 本工具只生成清单，不执行下载/安装"))
}

// ==================== Markdown 文件输出 ====================
// mdFilePath 输出文件路径：可执行文件所在目录下固定文件名（每次运行覆盖）
func mdFilePath() string {
	if exe, err := os.Executable(); err == nil {
		return filepath.Join(filepath.Dir(exe), "k8s-offline-install.md")
	}
	return "k8s-offline-install.md" // 兜底：当前工作目录
}

// writeMarkdown 把本次清单写成 Markdown 文件（每次覆盖同一文件）。
// 内容为标准 Markdown（表格 + 代码块），与终端输出信息一致但格式独立，
// 复制区用 ``` 代码块包裹，在 md 阅读器里也能一键复制
func writeMarkdown(v *Version, arch string, k8s []ImageEntry, plugin *PluginResult) (string, error) {
	mOnly, nOnly, both := classifyImages(k8s, plugin)
	var b strings.Builder
	w := func(format string, args ...any) { fmt.Fprintf(&b, format, args...) }

	w("# k8s %s 离线安装镜像清单\n\n", v.Raw)
	w("- **架构**：linux/%s\n", arch)
	w("- **网络插件**：%s %s\n", plugin.Name, plugin.Version)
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

	w("## 使用提示\n\n")
	w("1. 本清单镜像均为多架构 manifest list，下载时按目标架构指定平台：\n\n   ```\n   ctr images pull --platform linux/%s <镜像>\n   ```\n\n", arch)
	w("2. 离线导入：必须 `ctr -n k8s.io images import`（kubelet 只查 k8s.io 命名空间）\n")
	w("3. pod 网段：flannel 改 kube-flannel.yml 的 Network；calico 取消 CALICO_IPV4POOL_CIDR 注释改成 pod_cidr\n")
	w("4. 本工具只生成清单，不执行下载/安装\n")

	path := mdFilePath()
	if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
		return path, err
	}
	return path, nil
}

// ==================== 主流程 ====================
func main() {
	initColor() // 终端检测：TTY 启用颜色，管道/重定向自动禁色
	r := bufio.NewReader(os.Stdin)

	arch := chooseArch(r) // 第 1 步：架构
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已选择架构：linux/%s", arch)))

	v := inputVersion(r, arch) // 第 2 步：版本（格式/最低版本/官方存在性，最多重试 3 次）
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已确认版本：%s", v.Raw)))

	plugin := choosePlugin(r) // 第 3 步：插件（注册表动态选项）
	fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已选择插件：%s", plugin.Name())))

	// ---- k8s 镜像清单（官方常量运行时解析）----
	k8s, err := k8sImageList(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cRed, fmt.Sprintf("错误：%v", err)))
		os.Exit(1)
	}

	// ---- 插件镜像清单（官方清单实时提取）----
	res, err := plugin.Resolve(v, arch)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cRed, fmt.Sprintf("错误：%v", err)))
		os.Exit(1)
	}

	printResult(v, arch, k8s, res) // 第 4 步：打印清单（不下载不安装）

	// 第 5 步：同步写入 Markdown 文件（可执行文件目录下，每次覆盖）
	if path, err := writeMarkdown(v, arch, k8s, res); err != nil {
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cYel, fmt.Sprintf(">>> Markdown 写入失败（%v）", err)))
	} else {
		// 提示里只显示相对路径（相对当前工作目录），避免长串绝对路径刷屏
		if rel, relErr := filepath.Rel(cwd(), path); relErr == nil && !strings.HasPrefix(rel, "../") {
			path = rel
		}
		fmt.Fprintf(os.Stderr, "%s\n", cErr(cGreen, fmt.Sprintf(">>> 已保存 Markdown：%s（每次运行覆盖）", path)))
	}
}

// cwd 返回当前工作目录（失败时返回空串，Rel 会走兜底显示原路径）
func cwd() string {
	d, err := os.Getwd()
	if err != nil {
		return ""
	}
	return d
}
