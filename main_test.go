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

// fakeSearcher 是可控制返回值的测试替身，用于隔离 HTTP 层和 MMDB 数据库。
type fakeSearcher struct {
	region string // 模拟查询器返回的地区字符串。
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

// TestCombinedSearcher 验证旧 XDB 只在国家一致时补充省份和城市。
func TestCombinedSearcher(t *testing.T) {
	for _, tc := range []struct {
		name         string
		primary      fakeSearcher
		supplemental fakeSearcher
		want         string
		wantErr      bool
	}{
		{
			name:         "same country code supplements province and city",
			primary:      fakeSearcher{region: "Japan|||Alibaba|JP"},
			supplemental: fakeSearcher{region: "日本|Tokyo|Tokyo|Legacy ISP|JP"},
			want:         "Japan|Tokyo|Tokyo|Alibaba|JP",
		},
		{
			name:         "different country code leaves fields empty",
			primary:      fakeSearcher{region: "Japan|||Alibaba|JP"},
			supplemental: fakeSearcher{region: "Singapore|Central|Singapore|Legacy ISP|SG"},
			want:         "Japan|||Alibaba|JP",
		},
		{
			name:         "supplemental error keeps primary result",
			primary:      fakeSearcher{region: "Japan|||Alibaba|JP"},
			supplemental: fakeSearcher{err: errors.New("supplemental failure")},
			want:         "Japan|||Alibaba|JP",
		},
		{
			name:         "primary error is returned",
			primary:      fakeSearcher{err: errors.New("primary failure")},
			supplemental: fakeSearcher{region: "Japan|Tokyo|Tokyo|Legacy ISP|JP"},
			wantErr:      true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lookup := combinedSearcher{
				primary:      tc.primary,
				supplemental: tc.supplemental,
			}
			got, err := lookup.Search("8.216.83.27")
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("result = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEASITReservedRange 验证 33.0.0.0/8 使用固定的内部保留网段响应。
func TestEASITReservedRange(t *testing.T) {
	for _, ip := range []string{"33.0.0.0", "33.0.0.1", "33.255.255.255"} {
		t.Run(ip, func(t *testing.T) {
			rec := httptest.NewRecorder()
			newHandler(fakeSearcher{err: errors.New("database must not be queried")}).ServeHTTP(
				rec,
				httptest.NewRequest(http.MethodGet, "/"+ip, nil),
			)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
			}
			var got result
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			want := result{
				IP:       ip,
				Country:  "EASIT Reserved",
				Province: "EASIT Reserved",
				City:     "EASIT Reserved",
				ISP:      "EASIT",
			}
			if got != want {
				t.Fatalf("result = %+v, want %+v", got, want)
			}
		})
	}

	for _, ip := range []string{"32.255.255.255", "34.0.0.0"} {
		t.Run("outside "+ip, func(t *testing.T) {
			rec := httptest.NewRecorder()
			newHandler(fakeSearcher{region: "Country|Province|City|ISP|CC"}).ServeHTTP(
				rec,
				httptest.NewRequest(http.MethodGet, "/"+ip, nil),
			)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
			}
			var got result
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got.Country == "EASIT Reserved" {
				t.Fatalf("IP %s was incorrectly treated as reserved", ip)
			}
		})
	}
}

// TestLookupSourceIP 验证根路径会查询直连来源或可信代理传递的真实地址。
func TestLookupSourceIP(t *testing.T) {
	for _, tc := range []struct {
		name       string
		remoteAddr string
		xRealIP    string
		xForwarded string
		wantIP     string
	}{
		{
			name:       "direct client",
			remoteAddr: "203.0.113.10:4321",
			wantIP:     "203.0.113.10",
		},
		{
			name:       "nginx real IP",
			remoteAddr: "172.18.0.2:4321",
			xRealIP:    "198.51.100.20",
			wantIP:     "198.51.100.20",
		},
		{
			name:       "forwarded proxy chain",
			remoteAddr: "172.18.0.2:4321",
			xForwarded: "198.51.100.30, 172.18.0.3",
			wantIP:     "198.51.100.30",
		},
		{
			name:       "ignore spoofed public header",
			remoteAddr: "203.0.113.40:4321",
			xRealIP:    "198.51.100.99",
			wantIP:     "203.0.113.40",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remoteAddr
			req.Header.Set("X-Real-IP", tc.xRealIP)
			req.Header.Set("X-Forwarded-For", tc.xForwarded)
			rec := httptest.NewRecorder()
			newHandler(fakeSearcher{region: "Country|Province|City|ISP|CC"}).ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
			}
			var got result
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got.IP != tc.wantIP {
				t.Fatalf("IP = %q, want %q", got.IP, tc.wantIP)
			}
		})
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

// TestCORS 验证跨域 GET 响应和 OPTIONS 预检请求。
func TestCORS(t *testing.T) {
	t.Run("GET response", func(t *testing.T) {
		rec := httptest.NewRecorder()
		newHandler(fakeSearcher{region: "Country|Province|City|ISP|CC"}).ServeHTTP(
			rec,
			httptest.NewRequest(http.MethodGet, "/8.8.8.8", nil),
		)

		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("Access-Control-Allow-Origin = %q, want %q", got, "*")
		}
	})

	t.Run("preflight", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/8.8.8.8", nil)
		req.Header.Set("Origin", "https://example.com")
		req.Header.Set("Access-Control-Request-Method", http.MethodGet)
		rec := httptest.NewRecorder()
		newHandler(fakeSearcher{}).ServeHTTP(rec, req)

		if rec.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
		}
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Fatalf("Access-Control-Allow-Origin = %q, want %q", got, "*")
		}
		if got := rec.Header().Get("Access-Control-Allow-Methods"); got != "GET, OPTIONS" {
			t.Fatalf("Access-Control-Allow-Methods = %q, want %q", got, "GET, OPTIONS")
		}
	})
}

// TestRealDatabase 使用项目自带的 IPinfo Lite 和旧 XDB 执行一次真实集成查询。
func TestRealDatabase(t *testing.T) {
	// 与生产启动流程一致，直接使用编译进测试程序的数据库。
	primaryLookup, err := newIPinfoSearcher(embeddedIPv4Database)
	if err != nil {
		t.Fatal(err)
	}
	defer primaryLookup.Close()

	supplementalLookup, err := xdb.NewWithBuffer(xdb.IPv4, embeddedLegacyIPv4Database)
	if err != nil {
		t.Fatal(err)
	}
	defer supplementalLookup.Close()

	lookup := &combinedSearcher{
		primary:      primaryLookup,
		supplemental: supplementalLookup,
	}

	// 通过两个真实查询器调用 HTTP 处理器，分别验证国家冲突和国家一致的情况。
	for _, tc := range []struct {
		ip           string
		countryCode  string
		wantProvince string
		wantCity     string
	}{
		{
			ip:          "8.216.83.27",
			countryCode: "JP",
		},
		{
			ip:           "8.8.8.8",
			countryCode:  "US",
			wantProvince: "California",
		},
	} {
		t.Run(tc.ip, func(t *testing.T) {
			rec := httptest.NewRecorder()
			newHandler(lookup).ServeHTTP(
				rec,
				httptest.NewRequest(http.MethodGet, "/"+tc.ip, nil),
			)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
			}

			var got result
			if err := json.NewDecoder(rec.Body).Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got.IP != tc.ip ||
				got.CountryCode != tc.countryCode ||
				got.ISP == "" ||
				got.Province != tc.wantProvince ||
				got.City != tc.wantCity {
				t.Fatalf("unexpected real database result: %+v", got)
			}
		})
	}
}
