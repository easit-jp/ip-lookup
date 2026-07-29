# IP Lookup

基于 Go、[IPinfo Lite](https://ipinfo.io/lite) 和 ip2region XDB 的本地 IPv4 查询服务。两个数据库均通过 `go:embed` 编译进程序，查询过程不访问网络，部署时只需一个可执行文件。

IP address data powered by [IPinfo](https://ipinfo.io)。IPinfo Lite 数据采用 [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/) 许可。

## 启动

```bash
go run .
```

服务固定监听所有网卡的 `80` 端口。指定 IP 查询：

```bash
curl http://127.0.0.1/8.8.8.8
```

不指定 IP 时查询请求来源地址：

```bash
curl http://127.0.0.1/
```

响应示例：

```json
{"ip":"8.8.8.8","country":"United States","province":"California","city":"","isp":"Google LLC","country_code":"US"}
```

非法 IP 或数据库中不存在的 IP 返回 HTTP `404`：

```json
{"error":"IP not found"}
```

当前服务只接受 IPv4。IPinfo Lite 是主数据源，决定 `country`、`country_code` 和 `isp`，其中 `isp` 使用 AS 名称填充。旧 XDB 只用于补充 `province` 和 `city`：两库国家代码一致时采用 XDB 的省市，不一致、缺失或查询失败时保持为空。

更新数据库时，需要替换 `data/ipinfo_lite.mmdb` 或 `data/ip2region_v4.xdb` 并重新编译程序。IPinfo 下载 Token 不应写入源码、Dockerfile 或镜像。

接口允许任意来源跨域调用，支持 `GET` 和 `OPTIONS` 请求，不支持携带跨域凭据。

`33.0.0.0/8` 作为 EASIT 内部保留网段返回固定信息，不查询公共 IP 数据库：

```json
{"ip":"33.0.0.1","country":"EASIT Reserved","province":"EASIT Reserved","city":"EASIT Reserved","isp":"EASIT","country_code":""}
```

在 Nginx 后运行时，请覆盖客户端地址请求头：

```nginx
location / {
    proxy_pass http://ip-lookup:80;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
}
```

服务仅在直连来源为回环、私网或链路本地地址时信任这些代理头，以避免公网客户端伪造来源 IP。

## 构建

```bash
go build -o ip-lookup .
./ip-lookup
```

生成的 `ip-lookup` 已包含 MMDB 和 XDB 数据库，不依赖外部数据文件。

### Docker

构建当前机器架构的本地镜像：

```bash
docker build -t easit2/ip-lookup:latest .
```

使用 Buildx 构建本地 `linux/amd64` 镜像：

```bash
docker buildx build \
  --platform linux/amd64 \
  -t easit2/ip-lookup:latest \
  --load \
  .
```

登录 Docker Hub 后，构建并推送同时支持 `linux/amd64` 和 `linux/arm64` 的多架构镜像：

```bash
docker login
docker buildx build \
  --platform linux/amd64,linux/arm64 \
  -t easit2/ip-lookup:latest \
  --push \
  .
```

多架构镜像不能通过 `--load` 一次性加载到本地 Docker，通常直接使用 `--push` 发布。

## 测试

```bash
go test ./...
```
