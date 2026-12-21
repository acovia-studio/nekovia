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
  "address": "0.0.0.0",
  "listen": {
    "login": 30500,
    "survival": 30501
  },
  "servers": {
    "login": "127.0.0.1:25565",
    "survival": "127.0.0.1:25566"
  },
  "messages": {
    "login_unreachable": "Unable to connect to the server, please try again later.",
    "status_unavailable": "Server status is temporarily unavailable."
  },
  "ping_player_suffix": false,
  "http": {
    "enable": false,
    "address": "0.0.0.0",
    "port": 80
  }
}
```

| Field | Description |
| --- | --- |
| `address` | Listen address for every Minecraft port. Defaults to `0.0.0.0`. |
| `listen` | Map of server names to public listen ports. Every entry is a full proxy listener; ports range from 1 to 65535. Conflicts are detected when listeners bind. |
| `servers` | Map of server names to backend addresses. |
| `messages.login_unreachable` | Message shown when the selected backend cannot be reached, or when the handshake cannot be sent. |
| `messages.status_unavailable` | Fallback status description when a backend is unreachable; also used as the `error` for offline servers in `/api/status`. |
| `ping_player_suffix` | When true, player names in the Minecraft status sample are shown as `Server::Player`. Defaults to `false`. The HTTP API always returns raw player names. |
| `http.enable` | Enable the HTTP status endpoint. |
| `http.address` | HTTP listen address. Defaults to `0.0.0.0`. |
| `http.port` | HTTP listen port. Defaults to `80` when enabled. |

`servers` values may be `host`, `host:port`, or `[IPv6]:port`. A missing port means `25565`, matching Velocity. Backend addresses are not resolved through SRV records.

Each port is independent:

```text
proxy.example.com:30500 -> login
proxy.example.com:30501 -> survival
```

A server without a `listen` entry is only visible through `/api/status`; it cannot be joined directly through Nekovia.

Players connect to `proxy.example.com:30500` for the login entry. To switch to `survival`, the backend must transfer the client to `proxy.example.com:30501`, not directly to the survival server. The exact transfer command depends on the backend software; configure it with the proxy host and the port from `listen`.

Port conflicts are detected when the listeners are bound.

## Status behavior

Nekovia caches complete status responses for one second:

- Minecraft status response packets are cached by the listener's mapped server and the client's protocol version; `/api/status` caches its complete JSON body separately. Cache hits write the stored bytes directly without summarizing, sorting, or re-encoding.
- On a miss, every configured server is queried in parallel. Concurrent misses across keys share one in-flight backend query; concurrent misses for the same response also share one build, so each distinct response is built once. Backend status results are not retained after the query finishes. If a waiting request's context is canceled, it builds an offline status response immediately. Responses built after context expiry or cancellation are not cached.
- The cache holds at most 64 response entries (Minecraft packets and `/api/status` combined); expired entries are not served and are removed when reclaimed or when space is needed.
- `version.name`, the description, and the favicon come from the listener's mapped backend; `version.protocol` echoes the client's protocol. Server software names such as `Paper` or `Spigot` are stripped: `Paper 1.21.4` becomes `1.21.4`. If that backend is unreachable or has no version number, the version is just `Nekovia`.
- Backend status handshakes use a fixed protocol number instead of the client's.
- `players.online` is the sum over all reachable servers.
- `players.max` comes from the listener's mapped backend.
- `players.sample` concatenates all reachable servers' samples, optionally prefixes each player name with `<server>::` when `ping_player_suffix` is true, and sorts them by displayed name and ID. The client shows the sample in the order sent.
- This gives every port the network-wide online count and player list, while MOTD, version, and max belong to the server mapped to that port.
- If the mapped backend is unreachable, the description is `messages.status_unavailable` and no favicon is returned. Online counts and samples from other reachable servers are still included.
- If the mapped backend is online but has no description, the description is `Nekovia Reverse Proxy Server`.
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
      "max_count": 20,
      "players": [
        {"name": "Alice", "id": "..."}
      ]
    },
    "offline": {
      "online": false,
      "error": "Server status is temporarily unavailable.",
      "online_count": 0,
      "max_count": 0,
      "players": []
    }
  }
}
```

`online` is the sum over online servers. `max` is the sum of the online servers' maximum player counts. `players` is the aggregate player list with raw player names (unaffected by `ping_player_suffix`), sorted by name and ID. `servers` contains the per-server state. The `version` field contains the extracted version number, for example `1.21.4`. Offline servers omit `version` and `protocol` and use `messages.status_unavailable` as their `error`. The complete JSON response body is cached for one second, separately from Minecraft status packets.

## Notes

- All status and game traffic on a mapped port goes through Nekovia. Backends can be bound to private addresses.
- Transfer targets must point back to Nekovia. If a backend transfers clients directly to its own address, the client bypasses the proxy.
- The proxy does not preserve the player source IP. Backends that need the real client IP must use a proxy protocol or another solution.
- Every accepted connection is logged with the client address, local proxy address, mapped server, state (`status` or `login`), protocol version, and requested host. Login and transfer connections also include the player name read from Login Start. For example: `127.0.0.1:54321 -> lobby (127.0.0.1:30500): login::778 Steve => localhost`.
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
