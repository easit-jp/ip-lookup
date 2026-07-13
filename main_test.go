// HTTP 层测试使用内存请求，不需要实际监听网络端口。
package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lionsoul2014/ip2region/binding/golang/xdb"
)

// fakeSearcher 是可控制返回值的测试替身，用于隔离 HTTP 层和 XDB 数据库。
type fakeSearcher struct {
	region string // 模拟 ip2region 返回的地区字符串。
	err    error  // 模拟查询过程中发生的错误。
}

// Search 实现 searcher 接口，并返回测试用例预设的数据。
func (f fakeSearcher) Search(any) (string, error) { return f.region, f.err }

// TestLookup 验证成功查询会返回 200 和正确拆分的 JSON 字段。
func TestLookup(t *testing.T) {
	// 构造一次对 8.8.8.8 的内存 HTTP 请求。
	req := httptest.NewRequest(http.MethodGet, "/8.8.8.8", nil)
	rec := httptest.NewRecorder()
	newHandler(fakeSearcher{region: "United States|California|Mountain View|Google|US"}).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}

	// 解码响应，检查客户端依赖的主要字段。
	var got result
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.IP != "8.8.8.8" || got.Country != "United States" || got.ISP != "Google" || got.CountryCode != "US" {
		t.Fatalf("unexpected result: %+v", got)
	}
}

// TestNotFound 验证非法 IP、缺失记录和 IPv6 均返回 404。
func TestNotFound(t *testing.T) {
	// 使用表驱动测试覆盖所有“未找到”分支。
	for _, tc := range []struct {
		name   string
		path   string
		lookup fakeSearcher
	}{
		{name: "invalid IP", path: "/not-an-ip"},
		{name: "missing database record", path: "/8.8.8.8", lookup: fakeSearcher{}},
		{name: "IPv6 is unsupported", path: "/2001:4860:4860::8888"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			newHandler(tc.lookup).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
			}
		})
	}
}

// TestLookupError 验证底层数据库错误会转换为 500 响应。
func TestLookupError(t *testing.T) {
	rec := httptest.NewRecorder()
	lookup := fakeSearcher{err: errors.New("database error")}
	newHandler(lookup).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/8.8.8.8", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

// TestMethodNotAllowed 验证非 GET 请求会被拒绝。
func TestMethodNotAllowed(t *testing.T) {
	rec := httptest.NewRecorder()
	newHandler(fakeSearcher{}).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/8.8.8.8", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusMethodNotAllowed)
	}
}

// TestRealDatabase 使用项目自带的 XDB 文件执行一次真实集成查询。
func TestRealDatabase(t *testing.T) {
	// 与生产启动流程一致，直接使用编译进测试程序的数据库。
	lookup, err := xdb.NewWithBuffer(xdb.IPv4, embeddedIPv4Database)
	if err != nil {
		t.Fatal(err)
	}
	defer lookup.Close()

	// 通过真实查询器调用 HTTP 处理器，确认数据库和 binding 版本兼容。
	rec := httptest.NewRecorder()
	newHandler(lookup).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/8.8.8.8", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
	}
}
