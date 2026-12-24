# NEKOVIA

A minimal Minecraft Java proxy for groups of servers, written in Go.

Nekovia listens on one or more public ports. Each port is permanently mapped to one backend server, and all Minecraft status and game traffic on that port goes through Nekovia to that backend. Backends can stay private.

Server switching uses the vanilla `transfer` command. Backends transfer clients to Nekovia's public host and the port mapped to the target server; Nekovia does not intercept transfer packets.

## Quick start

```bash
go build .
./nekovia init
# edit config.json
./nekovia
```

`nekovia init` creates a default `config.json` in the current working directory. It refuses to overwrite an existing file.

When running the proxy, logs are written to stderr and to `logs/YYYY-MM-DD.log` in the working directory. If that file already exists, a `-1`, `-2`, ... suffix is added before `.log`.

## Commands

| Command | Description |
| --- | --- |
| `nekovia` | Run the proxy using `config.json` from the working directory. |
| `nekovia init` | Create a default `config.json`; fails if the file already exists. |

## Configuration

Nekovia reads `config.json` from the current working directory. A two-server setup looks like this:

```json
{
  "servers": [
    {
      "name": "login",
      "ip": "0.0.0.0",
      "port": 30500,
      "addr": "127.0.0.1:25565"
    },
    {
      "name": "survival",
      "ip": "0.0.0.0",
      "port": 30501,
      "addr": "127.0.0.1:25566",
      "motd": {
        "text": "Acovia MC",
        "color": "#ff8800",
        "extra": [
          { "text": " · 原版中世纪生存", "color": "gray" }
        ]
      },
      "favicon": "public/server-icon.png"
    }
  ],
  "max_players": 20,
  "messages": {
    "login_unreachable": "Unable to connect to the server, please try again later.",
    "status_unavailable": "Server status is temporarily unavailable.",
    "proxy_full": "The proxy is currently full, please try again later."
  },
  "ping_player_prefix": false,
  "http": {
    "enable": false,
    "address": "0.0.0.0",
    "port": 80
  }
}
```

| Field | Description |
| --- | --- |
| `servers` | Array of server entries. Each entry has a unique `name`, listen `ip`/`port`, and backend `addr`; optional display fields configure that server. |
| `servers[].name` | Unique server name used by `/api/status`, logs, and player prefix labels. Required. |
| `servers[].ip` | Listen IP for this server's Minecraft port. Must be a valid IP address; defaults to `0.0.0.0`. |
| `servers[].port` | Public Minecraft listen port for this server, 1 to 65535. Omit (or use `0`) for a server that is only visible through `/api/status`. At least one server must define a port. Conflicts are detected when listeners bind. |
| `servers[].addr` | Backend address: `host`, `host:port`, or `[IPv6]:port`. A missing port means `25565`, matching Velocity. Required. Backend addresses are not resolved through SRV records. |
| `servers[].motd` | Optional JSON chat component shown in the server list. A plain JSON string is also accepted. Overrides the backend description, even when the backend is offline. |
| `servers[].favicon` | Optional server icon: a path to a PNG file (relative to the working directory) or an existing `data:image/...` URI. Overrides the backend favicon when set. |
| `messages.login_unreachable` | Message shown when the selected backend cannot be reached, or when the handshake cannot be sent. |
| `messages.status_unavailable` | Fallback status description when a backend is unreachable; also used as the `error` for offline servers in `/api/status`. |
| `messages.proxy_full` | Login disconnect message when the proxy-wide player capacity is reached. |
| `max_players` | Global concurrent player (login/transfer) capacity for the whole proxy. `0`/omitted means unlimited. Status and ping requests are not counted. |
| `ping_player_prefix` | When true, player names in the Minecraft status sample are shown as `Server::Player`. Defaults to `false`. The HTTP API always returns raw player names. |
| `http.enable` | Enable the HTTP status endpoint. |
| `http.address` | HTTP listen address. Defaults to `0.0.0.0`. |
| `http.port` | HTTP listen port. Defaults to `80` when enabled. |

There is no top-level Minecraft listen address; each `servers` entry controls whether and where it listens via its own `ip` and `port`.

`motd` is passed through as a native Minecraft JSON text component and supports colors such as `#ff8800` or `gold`, styles and `extra` segments. A JSON string is accepted as a shorthand. `favicon` is read once at startup and base64-encoded into the `data:image/png;base64,...` form expected by the status protocol.

Each port is independent:

```text
proxy.example.com:30500 -> login
proxy.example.com:30501 -> survival
```

A server whose `port` is omitted is only visible through `/api/status`; it cannot be joined directly through Nekovia.

Players connect to `proxy.example.com:30500` for the login entry. To switch to `survival`, the backend must transfer the client to `proxy.example.com:30501`, not directly to the survival server. The exact transfer command depends on the backend software; configure it with the proxy host and that server entry's `port`.

Port conflicts are detected when the listeners are bound.

## Status behavior

Nekovia caches complete status responses for one second:

- Minecraft status response packets are cached by the listener's mapped server and the client's protocol version; `/api/status` caches its complete JSON body separately. Cache hits write the stored bytes directly without summarizing, sorting, or re-encoding.
- On a miss, every configured backend is queried in parallel. Concurrent queries for the same backend share one in-flight backend request, and concurrent misses for the same response also share one build, so each distinct response is built once. Backend status results are not retained after the query finishes. If a waiting request's context is canceled, it builds an offline status response immediately. Responses built after context expiry or cancellation are not cached.
- The cache holds at most 64 response entries (Minecraft packets and `/api/status` combined); expired entries are not served and are removed when reclaimed or when space is needed.
- Every listening port has one mapped backend for routing and metadata, while player counts aggregate all configured backends: `players.online` is the sum over reachable servers and `players.sample` concatenates reachable servers' samples. `version.name`, description and favicon come from the listener's mapped backend unless overridden in the server config; `version.protocol` echoes the client's protocol so ViaVersion-style backends show as compatible in the server list. Server software names such as `Paper` or `Spigot` are stripped: `Paper 1.21.4` becomes `1.21.4`. If the mapped backend is unreachable or has no version number, the version is just `Nekovia`.
- Backend status handshakes use a fixed protocol number instead of the client's.
- `players.max` uses the global `max_players` capacity when set, otherwise the mapped backend's max. Description and favicon use the server config overrides (`motd`, `favicon`) when set. Configured `motd`/`favicon` are shown even when the mapped backend is offline; otherwise the backend values are used. If the mapped backend is offline and no MOTD is configured, the description is `messages.status_unavailable` and no backend favicon is returned; online counts and samples from other reachable servers are still included.
- When `ping_player_prefix` is true, each player sample name is prefixed with the `<server>::` it came from, and players are sorted by displayed name and ID. The client shows the sample in the order sent.
- This gives every port the network-wide online count and player list, while MOTD, version, and max belong to the server mapped to that port.
- If the mapped backend is online but has no description and no configured MOTD, the description is `Nekovia Reverse Proxy Server`.
- The server-list latency shown by the client is its own round trip to Nekovia. Nekovia does not add any artificial delay or measure backend latency for this.
- If the status JSON exceeds the protocol string limit, the favicon is dropped first and the player sample is shortened until it fits. The online count is never changed.

## HTTP API

When `http.enable` is true:

```http
GET /api/status
```

The HTTP endpoint has no Minecraft port context and aggregates every configured server:

```json
{
  "online": 12,
  "max": 20,
  "players": [
    {"name": "Alice", "id": "..."},
    {"name": "Bob", "id": "..."}
  ],
  "servers": {
    "login": {
      "online": true,
      "version": "1.21.4",
      "protocol": 769,
      "online_count": 5,
      "players": [
        {"name": "Alice", "id": "..."}
      ]
    },
    "offline": {
      "online": false,
      "error": "Server status is temporarily unavailable.",
      "online_count": 0,
      "players": []
    }
  }
}
```

`online` is the sum over online servers. `max` is the global `max_players` capacity (`0` when unlimited), not a sum of backend maxima. `players` is the aggregate player list with raw player names (unaffected by `ping_player_prefix`), sorted by name and ID. `servers` contains the per-server state with each server's own `online_count` and `players`. Responses include `Access-Control-Allow-Origin: *` so browser pages can read the status API. The `version` field contains the extracted version number, for example `1.21.4`. Offline servers omit `version` and `protocol` and use `messages.status_unavailable` as their `error`. The complete JSON response body is cached for one second, separately from Minecraft status packets.

## Notes

- All status and game traffic on a mapped port goes through Nekovia. Backends can be bound to private addresses.
- Transfer targets must point back to Nekovia. If a backend transfers clients directly to its own address, the client bypasses the proxy.
- The proxy does not preserve the player source IP. Backends that need the real client IP must use a proxy protocol or another solution.
- Login and transfer connections are logged with the client address, local proxy address, mapped server, state (`login`), protocol version, requested host, and player name read from Login Start. For example: `127.0.0.1:54321 -> lobby (127.0.0.1:30500): login::778 Steve => localhost`. When that forwarded login connection ends, a disconnect line is logged, for example: `Steve disconnected from lobby (127.0.0.1:30500): login::778 127.0.0.1:54321`. Status and ping connections are not logged.
- The handshake parser accepts Minecraft 26.4's 1024-character host field; login forwarding preserves the original host string byte for byte.
- Nekovia does not route by hostname. The public port selects the backend.
- After the handshake and Login Start, traffic is raw TCP forwarding. Online mode, compression, and encryption are handled by the client and the selected backend.
- The player name comes from Login Start, so it identifies the name the client attempted to log in with; it does not prove the backend accepted the login.
- Only a failure to connect to the selected backend or to send the initial handshake or Login Start can show `messages.login_unreachable` to the player. Once raw forwarding starts, the proxy cannot safely insert a custom packet, so a later backend disconnect is seen as a normal connection close.

## Build

```bash
./build.sh
```

This creates Linux, macOS, and Windows archives for amd64 and arm64 under `build/`.
