# Develop docs

## Layout

```text
nekovia
├── main.go            entry point and command dispatch
├── log.go             console and daily log file setup
├── config.go          config.json: defaults, load, validation, init template
├── tunnel.go          Tunnel, Backend, listener, active session tracking
├── protocol.go        Minecraft VarInt, string, packet, and handshake codec
├── router.go          proxy-wide player router and capacity enforcement
├── proxy.go           proxy lifecycle: tunnels, HTTP server, response cache
├── session.go         one client connection: status and login handling
├── status.go          status response building, sorting, and response cache
├── http.go            GET /api/status built from the router
├── protocol_test.go   codec tests
├── log_test.go        log file naming tests
├── config_test.go     config, address, and init tests
├── status_test.go     status description and size-limit tests
├── proxy_test.go      fake backend integration tests
├── build.sh           cross-compile the release targets
├── README.md          user documentation
└── DEVELOP.md         this document
```

Build and test from the repository root:

```bash
go build .
go test ./...
```

If the global Go build cache is not writable, point `GOCACHE` at a directory in the workspace:

```bash
GOCACHE=$PWD/.gocache go test ./...
```

## Commands

`main` passes `os.Args[1:]` to `command`:

- no arguments: `run`, which loads `config.json` and starts the proxy
- `init`: `writeDefaultConfig`, which creates `config.json` and exits
- anything else: an error with usage text

`init` uses `os.O_CREATE|os.O_EXCL`, so an existing config is never overwritten. The generated file is JSON with two-space indentation, a trailing newline, and mode `0600`.

## Connection flow

```text
listener on port N (Tunnel)
        │
        ├── accept connection, register Session in Tunnel.Sessions
        ├── read packet frame
        ├── parse handshake
        │
        ├── next state 1 (status)
        │     read status request
        │     hit the one-second response cache or build from Router
        │     write status response
        │     answer ping packets with pong
        │
        └── next state 2 or 3 (login or transfer handshake)
              read Login Start and keep the raw frame
              register the Session in Router (reject duplicate name or full proxy)
              log the connection with the player name
              dial the backend mapped to port N
              on failure: unregister and send messages.login_unreachable
              replay the original handshake and Login Start frames
              copy both directions until either side closes
              unregister from Router and remove from Tunnel.Sessions
```

Every public port has one fixed backend. `Proxy` owns a slice of `Tunnel` values, each `Tunnel` owns a slice of its active `Session` values, and `Proxy.Router` indexes routed players by name. `newProxy` only initializes the proxy, its empty tunnel slice, and the router. `run` ranges over `config.Servers` and starts one goroutine per entry that calls `proxy.newTunnel(serverConfig)`; each tunnel is built with a `Backend` snapshot (name, normalized address, MOTD, favicon), binds its listener on `ip:port`, registers itself, and enters its own accept loop. A server without a `port` registers itself for HTTP status reporting and returns. A connection never switches backend after accept.

`Tunnel.serve` accepts connections and calls `Tunnel.serveConnection`, which creates a `Session` via `Tunnel.newSession`, records it in `Tunnel.Sessions`, runs `Session.serve`, and removes it on close. `Session` holds its `PlayerName`, its `Backend` copy (including the configured server `Name`), the proxy reference, connection state, handshake, and raw handshake frame; its methods keep the status and login flows linear.

`Router` owns `map[playerName]*Session` plus the global `max_players` capacity. Registration rejects duplicate active player names before checking capacity; unregistration only removes the entry if it still points to the same session. The login and transfer paths share the same flow.

The original handshake frame and Login Start frame are kept and replayed to the selected backend without rebuilding them. `parseLoginStart` reads only the packet ID and player name; all remaining version-specific Login Start fields are left untouched in the raw frame, so old and new protocols forward unchanged. Everything after Login Start is copied raw; Nekovia does not parse play, compression, or encryption packets.

Status and ping connections are not logged. Login connections are logged after Login Start is parsed as `remote -> server (local): login::protocol player => host`; after the backend handshake is written, the log write runs in the forwarding goroutine so it does not delay backend responses. When forwarding finishes, a disconnect line `player disconnected from server (local): login::protocol remote` is logged. Packet traffic is not logged.

## Status behavior

Nekovia never queries backend status. Status responses are derived from `Proxy.Router` and configured tunnel metadata.

`statusCache` stores complete response payloads rather than backend status results: Minecraft status response packets keyed by the listener's mapped server and client protocol, and the `/api/status` JSON body. Entries expire after `statusCacheTTL` (one second), and the map is limited to `maxCachedStatusPackets` entries; expired entries are removed when their key is reclaimed or before storing a new entry when the map is full. `getOrBuild` checks the cache first and only builds and stores on a miss.

For a Minecraft status request, `handleStatus` validates the request and calls `session.statusResponse`: a cache hit writes the stored packet directly; a miss builds the packet from `Router.snapshot()`. `session.buildStatus` reports the router session count, one sample player per routed player sorted by displayed name, `version.name` fixed to `Nekovia`, `version.protocol` echoing the client's protocol, `players.max` from global `max_players`, `description` from the tunnel's configured `motd` or `messages.status_unavailable`, and `favicon` from the tunnel's config. Each sample entry uses the player name and the zero UUID as `id`. When `ping_player_prefix` is true, each sample name is displayed as `<serverName>::<playerName>`. The final packet is framed and cached for one second.

The HTTP endpoint has no listener port context and remains global. `apiStatusResponse` reuses the cached JSON body on a hit; on a miss, `buildAPIStatus` reports `max_players` as `max`, the router player count as `online`, raw router player names with the zero UUID as `id` (unaffected by `ping_player_prefix`), and every configured tunnel in `servers` with its routed player count and players. Status connections in `Tunnel.Sessions` are not counted as players.

`marshalStatusResponse` keeps the final JSON inside the protocol's string limit: it drops the favicon first, then binary-searches the number of sample players that still fit. The online count is never changed.

## Configuration

`Config` (and its pure JSON `serverConfig`) is loaded with `encoding/json` and normalized before validation; derived runtime values live in `Backend` and `Tunnel`. `normalize` trims server names and IPs, defaults empty server IPs to `0.0.0.0`, fills the HTTP address, the HTTP port (when enabled), and the four default messages. `validate` checks that `servers` is non-empty, server names are unique and non-empty, each server `ip` parses as an IP address, at least one server has a valid public `port`, the port is in range, the HTTP port range is valid, top-level `max_players` is not negative, and per-server `motd` is a JSON string, object or array. Port availability and conflicts between listeners are detected when the listeners are bound. `proxy.newTunnel` builds one `Tunnel` per `serverConfig` with `proxy.buildTunnel` when `run` starts.

`tunnel.listen` binds each server entry's `ip:port`; HTTP has its own `http.address`/`http.port`. A server without a `port` (zero or omitted) is only reachable through `/api/status` aggregation and cannot be connected to directly. Top-level `max_players` is the proxy-wide concurrent player capacity; login and transfer connections register in `Router` before dialing a backend and unregister when the session ends, while status/ping connections do not enter the router. Duplicate active player names are rejected with `messages.already_connected`.

`ping_player_prefix` controls whether Minecraft status samples prefix player names with `<server>::`. It defaults to false, and the HTTP API never applies it.

`defaultConfig` builds the template used by `init`. It defines one server named `login` at `127.0.0.1:25565`, exposes it on `0.0.0.0:30500`, and includes the default messages so they are visible and editable.

`messages.login_unreachable` is sent as a login disconnect (packet `0x00` with a JSON text component) when the selected backend cannot be reached or the handshake or Login Start cannot be written. `messages.already_connected` is sent when the player name is already registered in the router, and `messages.proxy_full` when the global `max_players` capacity is reached. The proxy reads the client's Login Start before dialing, so the disconnect packet is not discarded on close. This is only possible before raw forwarding starts; once the backend has responded, the proxy cannot safely inject a packet.

## Address parsing

`buildTunnel` accepts server `addr` values in `host`, `host:port`, `[IPv6]:port`, and bare IPv6 forms. A missing port means `25565`, matching Velocity's `AddressUtil`. Backend addresses are not resolved through SRV records. A configured `favicon` path is read relative to the working directory and encoded as a `data:image/png;base64,...` URI; an existing `data:image/...` URI is passed through.

A forwarded login handshake still keeps the host the client originally requested.

The handshake parser accepts a host string of up to 1024 characters, covering Minecraft 26.4, and preserves its raw value. Login forwarding replays the original handshake byte for byte.

## Design notes

- There is one backend per public port. Virtual-host routing is intentionally not implemented.
- All status and game traffic on a mapped port goes through Nekovia. Backends can be private.
- Transfer packets are not intercepted. The backend sends the transfer target to the client, and the client connects to the Nekovia host and target port.
- Source IP is not preserved; backends see Nekovia's address.
- No external dependencies; the Minecraft codec is small and local.
- Tests start real TCP listeners for fake login backends, so the handshake, status aggregation from the router, status ping/pong, login failure, duplicate/capacity rejection, and raw forwarding paths are exercised end to end.
