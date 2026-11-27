# NEKOVIA

一个用 Go 编写的精简版 Minecraft Java 版群组服务器反向代理。

Nekovia 的核心流程是两件事：

- **服务器列表查询**：收到客户端的 status（ping）请求时，聚合所有后端服务器的在线人数与玩家列表，再返回给客户端。
- **登录转发**：其他连接原样转发到 `login` 指定的后端服务器，双向转发字节流，不解析、不翻译登录后的数据。

服务器的切换交给原版 `transfer` 命令，Nekovia 不处理 transfer 数据包，也不会代替客户端连接新的服务器。

## 配置

程序从**工作目录**读取 `config.json`（可直接复制 `config.example.json` 修改）：

```json
{
  "address": "0.0.0.0",
  "port": 30500,
  "login": "name1",
  "servers": {
    "name1": "one.example.com",
    "name2": "two.example.com",
    "name3": "thr.example.com"
  },
  "http": {
    "enable": false,
    "address": "0.0.0.0",
    "port": 80
  }
}
```

| 字段 | 说明 |
| --- | --- |
| `address` | 代理监听地址，缺省为 `0.0.0.0` |
| `port` | 代理监听端口，必填，范围 1–65535 |
| `login` | 登录服务器名，必须是 `servers` 中的一个键 |
| `servers` | 服务器名到后端地址的映射 |
| `http.enable` | 是否启用 HTTP 状态接口 |
| `http.address` | HTTP 监听地址，缺省为 `0.0.0.0` |
| `http.port` | HTTP 监听端口；启用时为 0 则使用 80 |

`servers` 的值可以是 `host`、`host:port` 或 `[IPv6]:port`；省略端口时使用 `25565`。

## 运行

```bash
go build .
./nekovia
```

把 `config.json` 放在执行命令的目录中，启动后监听 Minecraft 客户端与 HTTP 接口。

## 状态查询行为

- `version.name` 固定为 `Nekovia <login 服务器的版本名>`；登录服务器不可达时只返回 `Nekovia`。
- `version.protocol` 直接使用客户端握手包里的协议号，所以不同版本的客户端都不会看到“版本不兼容”。
- `players.online` 与 `players.max` 是所有**可达**后端服务器的总和。
- `players.sample` 是所有可达服务器玩家列表的拼接；不可达服务器按 0 人处理，不产生错误。
- 描述（MOTD）和服务器图标取自 `login` 服务器；登录服务器不可达时使用 `Nekovia` 描述、不返回图标。
- 聚合结果超过协议允许的字符串长度时，会先去掉图标，再按需截断玩家示例列表；在线人数仍然保持完整。

## HTTP 状态接口

启用 `http` 后：

```http
GET /api/status
```

返回 JSON：

```json
{
  "online": 12,
  "max": 200,
  "players": [
    {"name": "Alice", "id": "..."}
  ],
  "servers": {
    "name1": {
      "online": true,
      "version": "1.21.4",
      "protocol": 769,
      "online_count": 5,
      "max_count": 20,
      "players": [
        {"name": "Alice", "id": "..."}
      ]
    },
    "name2": {
      "online": false,
      "online_count": 0,
      "max_count": 0,
      "players": []
    }
  }
}
```

`online` / `max` / `players` 是聚合后的总数，`servers` 里是每台服务器的状态。不可达服务器的 `version` 与 `protocol` 会省略。

## 注意

- 所有非 ping 连接都会进入 `login` 服务器，不按客户端请求的域名做分流。
- 登录后的流量是纯 TCP 转发；在线模式、压缩、加密等都由客户端和 login 服务器自行处理。
- `transfer` 的目标地址由后端下发，客户端会直接连接该地址。请确保客户端能够访问 transfer 目标。
- 代理不会修改玩家的来源 IP；需要真实 IP 的后端应自行使用代理协议或其他方案。

## 构建发布包

```bash
./build.sh
```

会在 `build/` 下生成 Linux、macOS、Windows 的 amd64/arm64 压缩包。
