// Package main 实现一个基于 ip2region 的 IPv4 HTTP 查询服务。
package main

import (
	_ "embed"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
)

// embeddedIPv4Database 在编译期将 XDB 数据库嵌入可执行文件。
// 部署时不再需要单独复制 data/ip2region_v4.xdb。
//
//go:embed data/ip2region_v4.xdb
var embeddedIPv4Database []byte

// listenAddress 固定服务监听端口，不接受命令行参数或环境变量覆盖。
const listenAddress = ":3000"

// searcher 定义 IP 查询器所需的最小接口。
// 使用接口可以将 HTTP 层与具体的 ip2region 实现解耦，并方便测试。
type searcher interface {
	Search(any) (string, error)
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
	lookup, err := xdb.NewWithBuffer(xdb.IPv4, embeddedIPv4Database)
	if err != nil {
		slog.Error("create ip2region searcher", "error", err)
		os.Exit(1)
	}
	defer lookup.Close()

	// 设置读取请求头和空闲连接超时，防止连接长期占用服务资源。
	server := &http.Server{
		Addr:              listenAddress,
		Handler:           newHandler(lookup),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	// ListenAndServe 正常关闭时会返回 http.ErrServerClosed，不将其视为故障。
	slog.Info("IP lookup service started", "address", "http://0.0.0.0"+listenAddress, "database", "embedded")
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("HTTP server stopped", "error", err)
		os.Exit(1)
	}
}

// newHandler 创建服务的 HTTP 处理器。
// 路由格式为 GET /{ipv4}，查询成功返回 JSON，未找到返回 404。
func newHandler(lookup searcher) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 查询接口只允许 GET 请求，其他方法返回 405 并声明允许的方法。
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}

		// 从 URL 路径中提取 IP，并拒绝空值、非法地址、IPv6 和多层路径。
		ipText := strings.TrimPrefix(r.URL.Path, "/")
		ip := net.ParseIP(ipText)
		if ip == nil || ip.To4() == nil || strings.Contains(ipText, "/") {
			writeError(w, http.StatusNotFound, "IP not found")
			return
		}

		// ip2region 返回空字符串表示数据库中没有对应的地址段。
		region, err := lookup.Search(ipText)
		if err != nil {
			slog.Error("ip2region query failed", "ip", ipText, "error", err)
			writeError(w, http.StatusInternalServerError, "lookup failed")
			return
		}
		if region == "" {
			writeError(w, http.StatusNotFound, "IP not found")
			return
		}

		// 官方 XDB 数据固定使用“国家|省份|城市|运营商|国家代码”格式。
		parts := strings.SplitN(region, "|", 5)
		if len(parts) != 5 {
			slog.Error("unexpected ip2region result", "ip", ipText, "region", region)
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

// cleanField 将 ip2region 用于表示未知值的 "0" 转为空字符串。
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
