# IP Lookup

基于 Go 和 [ip2region](https://github.com/lionsoul2014/ip2region) 的本地 IPv4 查询服务。XDB 数据库通过 `go:embed` 编译进程序，查询过程不访问网络，部署时只需一个可执行文件。

## 启动

```bash
go run .
```

服务固定监听所有网卡的 `3000` 端口：

```bash
curl http://127.0.0.1:3000/8.8.8.8
```

响应示例：

```json
{"ip":"8.8.8.8","country":"United States","province":"California","city":"Mountain View","isp":"Google","country_code":"US"}
```

非法 IP 或数据库中不存在的 IP 返回 HTTP `404`：

```json
{"error":"IP not found"}
```

当前服务只接受 IPv4。更新数据库时，需要替换 `data/ip2region_v4.xdb` 并重新编译程序。

## 构建

```bash
go build -o ip-lookup .
./ip-lookup
```

生成的 `ip-lookup` 已包含 XDB 数据库，不依赖外部数据文件。

## 测试

```bash
go test ./...
```
