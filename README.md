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
    "proxy_full": "The proxy is currently full, please try again later.",
    "already_connected": "This player is already connected."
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
| `servers[].motd` | Optional JSON chat component shown in the server list. A plain JSON string is also accepted. |
| `servers[].favicon` | Optional server icon: a path to a PNG file (relative to the working directory) or an existing `data:image/...` URI. |
| `messages.login_unreachable` | Message shown when the selected backend cannot be reached, or when the handshake cannot be sent. |
| `messages.status_unavailable` | Fallback status description for servers without a configured `motd`. |
| `messages.proxy_full` | Login disconnect message when the proxy-wide player capacity is reached. |
| `messages.already_connected` | Login disconnect message when a player with the same name is already connected through the proxy. |
| `max_players` | Global concurrent player capacity for the whole proxy, and the `players.max` value in Minecraft status responses. `0`/omitted means unlimited. Status and ping requests are not counted. |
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

Nekovia does not query backends for status. The proxy keeps a router of active login/transfer players, and both Minecraft status responses and `/api/status` are derived from that router.

- Active login and transfer sessions are registered by player name in the proxy-wide router. A second connection with a player name already in the router is rejected with `messages.already_connected`; the global `max_players` capacity is enforced at the same time and rejects with `messages.proxy_full`. The entry is removed when the forwarded connection ends.
- Every `Tunnel` tracks all of its active sessions, including status connections; the router tracks only routed players.
- A Minecraft status response reports the router's current player count and one sample entry per routed player. Sample entries always use the zero UUID (`00000000-0000-0000-0000-000000000000`) for `id`; Nekovia only needs the player name and does not read or expose the client's UUID. `version.name` is always `Nekovia`, and `version.protocol` echoes the client's protocol. `description` uses the listener's configured `motd`, or `messages.status_unavailable` when none is configured. `favicon` comes from the listener's config, and `players.max` uses the global `max_players`.
- When `ping_player_prefix` is true, each sample player name is displayed as `<server>::<player>`, using the server name the player is routed through. Players are sorted by displayed name before the response is built.
- Complete Minecraft status response packets are cached per listener server name and client protocol for one second. A cached packet is written directly; on a miss, the response is built from the current router snapshot and cached.
- If the status JSON exceeds the protocol string limit, the favicon is dropped first and the player sample is shortened until it fits. The online count is never changed.
- The server-list latency shown by the client is its own round trip to Nekovia. Nekovia does not add any artificial delay or measure backend latency for this.

## HTTP API

When `http.enable` is true:

```http
GET /api/status
```

The HTTP endpoint has no Minecraft port context and reports the router and every configured tunnel:

```json
{
  "online": 12,
  "max": 20,
  "players": [
    {"name": "Alice", "id": "00000000-0000-0000-0000-000000000000"},
    {"name": "Bob", "id": "00000000-0000-0000-0000-000000000000"}
  ],
  "servers": {
    "login": {
      "online": true,
      "online_count": 5,
      "players": [
        {"name": "Alice", "id": "00000000-0000-0000-0000-000000000000"}
      ]
    },
    "status-only": {
      "online": true,
      "online_count": 0,
      "players": []
    }
  }
}
```

`online` is the number of players in the router. `max` is the global `max_players` capacity (`0` when unlimited). `players` is the router's player list with raw names (unaffected by `ping_player_prefix`) and the zero UUID as `id`, sorted by name. `servers` contains every configured server with its routed player count and players; status connections are not counted. Responses include `Access-Control-Allow-Origin: *` so browser pages can read the status API. The complete JSON response body is cached for one second, separately from Minecraft status packets.

## Notes

- All status and game traffic on a mapped port goes through Nekovia. Backends can be bound to private addresses.
- Transfer targets must point back to Nekovia. If a backend transfers clients directly to its own address, the client bypasses the proxy.
- The proxy does not preserve the player source IP. Backends that need the real client IP must use a proxy protocol or another solution.
- Login and transfer connections are logged with the client address, local proxy address, mapped server, state (`login`), protocol version, requested host, and player name read from Login Start. For example: `127.0.0.1:54321 -> lobby (127.0.0.1:30500): login::778 Steve => localhost`. When that forwarded login connection ends, a disconnect line is logged, for example: `Steve disconnected from lobby (127.0.0.1:30500): login::778 127.0.0.1:54321`. Status and ping connections are not logged.
- The handshake parser accepts Minecraft 26.4's 1024-character host field; login forwarding preserves the original host string byte for byte.
- Nekovia does not route by hostname. The public port selects the backend.
- After the handshake and Login Start, traffic is raw TCP forwarding. Online mode, compression, and encryption are handled by the client and the selected backend.
- The player name comes from Login Start and is used for the connection log, router, and status output. The proxy ignores the rest of Login Start, including version-specific UUID/signature fields, and always exposes the zero UUID in status samples. The proxy rejects duplicate active player names across all tunnels with `messages.already_connected`.
- Only a failure to connect to the selected backend or to send the initial handshake or Login Start can show `messages.login_unreachable` to the player. Once raw forwarding starts, the proxy cannot safely insert a custom packet, so a later backend disconnect is seen as a normal connection close.

## Build

```bash
./build.sh
```

This creates Linux, macOS, and Windows archives for amd64 and arm64 under `build/`.
