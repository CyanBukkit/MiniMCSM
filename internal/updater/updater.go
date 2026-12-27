//go:build linux

package updater

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultManifestURL 是发布清单的默认地址(可用环境变量 MINIMCSM_MANIFEST_URL 覆盖,便于测试)。
const DefaultManifestURL = "https://gitee.com/cyanbukkit/MiniMCSM/raw/master/dist/version.json"
const GitHubManifestURL = "https://raw.githubusercontent.com/CyanBukkit/MiniMCSM/main/dist/version.json"

// BinaryEntry 描述某个平台对应的发布文件
type BinaryEntry struct {
	File   string `json:"file"`
	SHA256 string `json:"sha256"`
}

// Manifest 是 version.json 的结构
type Manifest struct {
	Version   string                 `json:"version"`
	Published string                 `json:"published"`
	Binaries  map[string]BinaryEntry `json:"binaries"`
}

// ManifestURLForSource 显式来源优先；未指定时保留自定义清单 URL 的既有行为。
func ManifestURLForSource(source string) (string, error) {
	if source == "" {
		if v := os.Getenv("MINIMCSM_MANIFEST_URL"); v != "" {
			return v, nil
		}
		source = os.Getenv("MINIMCSM_SOURCE")
	}
	switch source {
	case "", "gitee":
		return DefaultManifestURL, nil
	case "github":
		return GitHubManifestURL, nil
	default:
		return "", fmt.Errorf("不支持的来源 %q，请使用 gitee 或 github", source)
	}
}

// ManifestURL 保留原有默认地址接口。
func ManifestURL() string {
	if v := os.Getenv("MINIMCSM_MANIFEST_URL"); v != "" {
		return v
	}
	return DefaultManifestURL
}

// BinaryURL 由清单地址推导二进制下载地址(同目录下的 <file>)
func BinaryURL(manifestURL, file string) string {
	idx := strings.LastIndex(manifestURL, "/")
	if idx < 0 {
		return file
	}
	return manifestURL[:idx+1] + file
}

// FetchManifest 拉取并解析 version.json。
// 校验:HTTP 200;响应是 JSON(Gitee raw 对大文件/异常可能返回 HTML,
// 通过 Content-Type 或首字符非 '{' 兜底识别)。
func FetchManifest(url string) (*Manifest, error) {
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return nil, fmt.Errorf("拉取版本清单失败: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("拉取版本清单失败: HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("读取版本清单失败: %w", err)
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	trimmed := strings.TrimSpace(string(body))
	isJSONCT := strings.Contains(ct, "json") || strings.Contains(ct, "text/plain") || ct == ""
	if !isJSONCT || len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("版本清单响应不是合法 JSON(Content-Type=%q)", ct)
	}

	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("解析版本清单失败: %w", err)
	}
	if m.Version == "" || len(m.Binaries) == 0 {
		return nil, fmt.Errorf("版本清单缺少必要字段(version/binaries)")
	}
	return &m, nil
}

// parseVersion 把 "v1.2.3" / "1.2" 解析为 [1,2,3] / [1,2,0]
func parseVersion(v string) ([3]int, error) {
	var out [3]int
	s := strings.TrimSpace(v)
	s = strings.TrimPrefix(s, "v")
	s = strings.TrimPrefix(s, "V")
	if s == "" {
		return out, fmt.Errorf("空版本号")
	}
	parts := strings.Split(s, ".")
	if len(parts) > 3 {
		parts = parts[:3]
	}
	for i, p := range parts {
		// 容忍 "1.2.3-beta" 之类的后缀,只取数字前缀
		numEnd := 0
		for numEnd < len(p) && p[numEnd] >= '0' && p[numEnd] <= '9' {
			numEnd++
		}
		if numEnd == 0 {
			return out, fmt.Errorf("非法版本号段 %q", p)
		}
		n, err := strconv.Atoi(p[:numEnd])
		if err != nil {
			return out, fmt.Errorf("非法版本号段 %q", p)
		}
		out[i] = n
	}
	return out, nil
}

// CompareVersion 语义化比较 current 与 latest。
// 返回 -1(current 更旧) / 0(相等) / 1(current 更新)。容忍 "v" 前缀与缺段。
func CompareVersion(current, latest string) int {
	c, err1 := parseVersion(current)
	l, err2 := parseVersion(latest)
	if err1 != nil || err2 != nil {
		// 解析失败时退化为字符串比较,保证确定性
		if current == latest {
			return 0
		}
		if current < latest {
			return -1
		}
		return 1
	}
	for i := 0; i < 3; i++ {
		if c[i] < l[i] {
			return -1
		}
		if c[i] > l[i] {
			return 1
		}
	}
	return 0
}

// DownloadAndVerify 下载 url 到 os.TempDir() 临时文件,流式计算 sha256 并比对。
// 不匹配则删除临时文件并报错。成功时返回临时文件路径(调用方负责后续处理)。
func DownloadAndVerify(url, expectSHA256 string) (string, error) {
	client := &http.Client{Timeout: 5 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return "", fmt.Errorf("下载失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载失败: HTTP %d", resp.StatusCode)
	}

	tmp, err := os.CreateTemp("", "minimcsm-update-*")
	if err != nil {
		return "", fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}

	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		cleanup()
		return "", fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("落盘临时文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("关闭临时文件失败: %w", err)
	}

	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, strings.TrimSpace(expectSHA256)) {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("SHA256 校验不匹配: 期望 %s, 实际 %s", expectSHA256, got)
	}
	return tmpPath, nil
}

// ReplaceSelf 用 tmpPath 替换当前可执行文件。
// 先尝试 os.Rename(同设备原子替换);跨设备(EXDEV)失败则复制后替换。
// Linux 下 rename 覆盖运行中的二进制是安全的。
func ReplaceSelf(tmpPath string) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("定位自身可执行文件失败: %w", err)
	}
	self, err = filepath.EvalSymlinks(self)
	if err != nil {
		return fmt.Errorf("解析自身真实路径失败: %w", err)
	}

	if err := os.Chmod(tmpPath, 0755); err != nil {
		return fmt.Errorf("设置执行权限失败: %w", err)
	}

	if err := os.Rename(tmpPath, self); err == nil {
		return nil
	}

	// 跨设备等 rename 失败场景:复制覆盖
	src, err := os.Open(tmpPath)
	if err != nil {
		return fmt.Errorf("打开下载文件失败: %w", err)
	}
	defer src.Close()
	dst, err := os.OpenFile(self, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0755)
	if err != nil {
		return fmt.Errorf("打开自身文件失败: %w", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return fmt.Errorf("写入自身文件失败: %w", err)
	}
	if err := dst.Close(); err != nil {
		return fmt.Errorf("关闭自身文件失败: %w", err)
	}
	_ = os.Remove(tmpPath)
	return nil
}

// RestartDaemon 重启守护进程:优先 systemctl --user;失败则 pkill 兜底。
// 之后由调用方做一次 ping(client.Dial 会自动拉起新 daemon)。
func RestartDaemon() {
	if err := exec.Command("systemctl", "--user", "restart", "minimcsm").Run(); err == nil {
		return
	}
	// pkill 兜底:[m] 写法避免匹配到自身命令行
	_ = exec.Command("sh", "-c", `pkill -f "[m]inimcsm daemon" 2>/dev/null || true`).Run()
	time.Sleep(1 * time.Second)
}
