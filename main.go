// Package main 实现一个基于 IPinfo Lite 的 IPv4 HTTP 查询服务。
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
	"github.com/oschwald/maxminddb-golang/v2"
)

// embeddedIPv4Database 在编译期将 IPinfo Lite MMDB 数据库嵌入可执行文件。
// 部署时不再需要单独复制 data/ipinfo_lite.mmdb。
//
//go:embed data/ipinfo_lite.mmdb
var embeddedIPv4Database []byte

// embeddedLegacyIPv4Database 保留旧 XDB 数据库，仅用于补充省份和城市。
//
//go:embed data/ip2region_v4.xdb
var embeddedLegacyIPv4Database []byte

// listenAddress 固定服务监听端口，不接受命令行参数或环境变量覆盖。
const listenAddress = ":80"

// searcher 定义 IP 查询器所需的最小接口。
// 使用接口可以将 HTTP 层与具体的 MMDB 实现解耦，并方便测试。
type searcher interface {
	Search(any) (string, error)
}

// ipinfoRecord 只解码现有 HTTP 接口需要的 IPinfo Lite 字段。
type ipinfoRecord struct {
	ASName      string `maxminddb:"as_name"`
	CountryCode string `maxminddb:"country_code"`
	Country     string `maxminddb:"country"`
}

// ipinfoSearcher 将 IPinfo Lite 的 MMDB 查询结果适配为现有 HTTP 层使用的格式。
type ipinfoSearcher struct {
	reader *maxminddb.Reader
}

// combinedSearcher 以 IPinfo 为主数据源，以旧 XDB 为省市补充数据源。
type combinedSearcher struct {
	primary      searcher
	supplemental searcher
}

// newIPinfoSearcher 从内存中的 MMDB 数据创建查询器，并验证数据库类型。
func newIPinfoSearcher(database []byte) (*ipinfoSearcher, error) {
	reader, err := maxminddb.OpenBytes(database)
	if err != nil {
		return nil, err
	}
	if reader.Metadata.DatabaseType != "ipinfo bundle_location_lite.mmdb" {
		_ = reader.Close()
		return nil, fmt.Errorf("unexpected MMDB database type %q", reader.Metadata.DatabaseType)
	}
	return &ipinfoSearcher{reader: reader}, nil
}

// Search 查询 IPinfo Lite，并保持原有“国家|省份|城市|运营商|国家代码”内部格式。
// Lite 数据不包含省份和城市；运营商字段使用 AS 名称填充。
func (s *ipinfoSearcher) Search(value any) (string, error) {
	ipText, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("IP must be a string")
	}
	ip, err := netip.ParseAddr(ipText)
	if err != nil {
		return "", err
	}

	lookupResult := s.reader.Lookup(ip)
	if err := lookupResult.Err(); err != nil {
		return "", err
	}
	if !lookupResult.Found() {
		return "", nil
	}

	var record ipinfoRecord
	if err := lookupResult.Decode(&record); err != nil {
		return "", err
	}
	return strings.Join([]string{
		record.Country,
		"",
		"",
		record.ASName,
		record.CountryCode,
	}, "|"), nil
}

// Close 释放 MMDB 查询器占用的资源。
func (s *ipinfoSearcher) Close() error {
	return s.reader.Close()
}

// Search 先查询 IPinfo；仅当旧 XDB 的国家与 IPinfo 一致时补充省份和城市。
func (s *combinedSearcher) Search(value any) (string, error) {
	primaryRegion, err := s.primary.Search(value)
	if err != nil || primaryRegion == "" {
		return primaryRegion, err
	}

	primaryParts := strings.SplitN(primaryRegion, "|", 5)
	if len(primaryParts) != 5 {
		return "", fmt.Errorf("unexpected primary result %q", primaryRegion)
	}

	supplementalRegion, err := s.supplemental.Search(value)
	if err != nil {
		slog.Warn("supplemental XDB query failed", "ip", value, "error", err)
		return primaryRegion, nil
	}
	if supplementalRegion == "" {
		return primaryRegion, nil
	}

	supplementalParts := strings.SplitN(supplementalRegion, "|", 5)
	if len(supplementalParts) != 5 {
		slog.Warn("unexpected supplemental XDB result", "ip", value, "region", supplementalRegion)
		return primaryRegion, nil
	}
	if sameCountry(primaryParts, supplementalParts) {
		primaryParts[1] = supplementalParts[1]
		primaryParts[2] = supplementalParts[2]
	}
	return strings.Join(primaryParts, "|"), nil
}

// sameCountry 优先比较 ISO 国家代码；代码缺失时才比较国家名称。
func sameCountry(primary, supplemental []string) bool {
	primaryCode := cleanField(strings.TrimSpace(primary[4]))
	supplementalCode := cleanField(strings.TrimSpace(supplemental[4]))
	if primaryCode != "" && supplementalCode != "" {
		return strings.EqualFold(primaryCode, supplementalCode)
	}

	primaryCountry := cleanField(strings.TrimSpace(primary[0]))
	supplementalCountry := cleanField(strings.TrimSpace(supplemental[0]))
	return primaryCountry != "" &&
		supplementalCountry != "" &&
		strings.EqualFold(primaryCountry, supplementalCountry)
}

// result 是查询成功时返回给客户端的 JSON 数据结构。
type result struct {
	IP          string `json:"ip"`           // 客户端查询的 IPv4 地址。
	Country     string `json:"country"`      // 国家或地区名称。
	Province    string `json:"province"`     // 省、州或一级行政区。
	City        string `json:"city"`         // 城市名称。
	ISP         string `json:"isp"`          // 网络运营商名称。
	CountryCode string `json:"country_code"` // ISO 3166-1 alpha-2 国家代码。
}

func main() {
	// 直接使用编译进程序的数据库创建查询器，不产生磁盘 I/O。
	// 内存查询器可以安全地被多个 HTTP 请求并发使用。
	primaryLookup, err := newIPinfoSearcher(embeddedIPv4Database)
	if err != nil {
		slog.Error("create IPinfo searcher", "error", err)
		os.Exit(1)
	}
	defer primaryLookup.Close()

	supplementalLookup, err := xdb.NewWithBuffer(xdb.IPv4, embeddedLegacyIPv4Database)
	if err != nil {
		slog.Error("create supplemental XDB searcher", "error", err)
		os.Exit(1)
	}
	defer supplementalLookup.Close()

	lookup := &combinedSearcher{
		primary:      primaryLookup,
		supplemental: supplementalLookup,
	}

	// 设置读取请求头和空闲连接超时，防止连接长期占用服务资源。
	server := &http.Server{
		Addr:              listenAddress,
		Handler:           newHandler(lookup),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// ListenAndServe 正常关闭时会返回 http.ErrServerClosed，不将其视为故障。
	slog.Info(
		"IP lookup service started",
		"address", "http://0.0.0.0"+listenAddress,
		"database", "embedded IPinfo + supplemental XDB",
	)
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("HTTP server stopped", "error", err)
		os.Exit(1)
	}
}

// newHandler 创建服务的 HTTP 处理器。
// GET /{ipv4} 查询指定地址，GET / 查询请求来源地址。
func newHandler(lookup searcher) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		// 查询接口只允许 GET 请求，其他方法返回 405 并声明允许的方法。
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET, OPTIONS")
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		// 优先查询 URL 中指定的 IP；未指定时查询请求来源 IP。
		ipText := strings.TrimPrefix(r.URL.Path, "/")
		if ipText == "" {
			ipText = sourceIPv4(r)
		}
		ip := net.ParseIP(ipText)
		if ip == nil || ip.To4() == nil || strings.Contains(ipText, "/") {
			writeError(w, http.StatusNotFound, "IP not found")
			return
		}

		// 33.0.0.0/8 是 EASIT 内部保留网段，不查询公共 IP 数据库。
		if ip.To4()[0] == 33 {
			writeJSON(w, http.StatusOK, result{
				IP:       ipText,
				Country:  "EASIT Reserved",
				Province: "EASIT Reserved",
				City:     "EASIT Reserved",
				ISP:      "EASIT",
			})
			return
		}

		// 查询器返回空字符串表示数据库中没有对应的地址段。
		region, err := lookup.Search(ipText)
		if err != nil {
			slog.Error("IPinfo query failed", "ip", ipText, "error", err)
			writeError(w, http.StatusInternalServerError, "lookup failed")
			return
		}
		if region == "" {
			writeError(w, http.StatusNotFound, "IP not found")
			return
		}

		// 查询器使用“国家|省份|城市|运营商|国家代码”内部格式，
		// 确保切换数据源后对外 JSON 接口完全不变。
		parts := strings.SplitN(region, "|", 5)
		if len(parts) != 5 {
			slog.Error("unexpected IPinfo result", "ip", ipText, "region", region)
			writeError(w, http.StatusInternalServerError, "invalid database result")
			return
		}

		// 将数据库字段转换为稳定、易使用的 JSON 对象。
		writeJSON(w, http.StatusOK, result{
			IP:          ipText,
			Country:     cleanField(parts[0]),
			Province:    cleanField(parts[1]),
			City:        cleanField(parts[2]),
			ISP:         cleanField(parts[3]),
			CountryCode: cleanField(parts[4]),
		})
	})
}

// sourceIPv4 返回请求来源 IPv4。只有直连来源为回环、私网或链路本地地址时，
// 才信任反向代理头，防止公网客户端直接伪造 X-Real-IP。
func sourceIPv4(r *http.Request) string {
	remoteIP := parseRemoteIP(r.RemoteAddr)
	if remoteIP == nil {
		return ""
	}

	if isTrustedProxy(remoteIP) {
		if value := strings.TrimSpace(r.Header.Get("X-Real-IP")); value != "" {
			return normalizedIPv4(value)
		}
		if value := r.Header.Get("X-Forwarded-For"); value != "" {
			return forwardedIPv4(value)
		}
	}

	return normalizedIPv4(remoteIP.String())
}

// parseRemoteIP 从 net/http 的 RemoteAddr（通常为 host:port）中提取 IP。
func parseRemoteIP(remoteAddr string) net.IP {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err == nil {
		return net.ParseIP(host)
	}
	return net.ParseIP(remoteAddr)
}

// isTrustedProxy 判断直连来源是否属于常见的本机或容器内部代理网络。
func isTrustedProxy(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// forwardedIPv4 从代理链右侧向左查找第一个非内部代理地址。
func forwardedIPv4(value string) string {
	parts := strings.Split(value, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		candidate := strings.TrimSpace(parts[i])
		ip := net.ParseIP(candidate)
		if ip == nil {
			continue
		}
		if !isTrustedProxy(ip) {
			return normalizedIPv4(candidate)
		}
	}
	if len(parts) > 0 {
		return normalizedIPv4(strings.TrimSpace(parts[0]))
	}
	return ""
}

// normalizedIPv4 校验并返回规范化的 IPv4 文本。
func normalizedIPv4(value string) string {
	ip := net.ParseIP(value)
	if ip == nil || ip.To4() == nil {
		return ""
	}
	return ip.To4().String()
}

// cleanField 将旧数据源用于表示未知值的 "0" 转为空字符串。
func cleanField(value string) string {
	if value == "0" {
		return ""
	}
	return value
}

// writeError 以统一的 JSON 结构写入错误响应。
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// writeJSON 设置响应类型、HTTP 状态码并编码 JSON 响应体。
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		slog.Error("write JSON response", "error", err)
	}
}
