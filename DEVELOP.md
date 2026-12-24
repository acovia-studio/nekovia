# Develop docs

## Layout

```text
nekovia
├── main.go            entry point and command dispatch
├── log.go             console and daily log file setup
├── config.go          config.json: defaults, load, validation, init template
├── tunnel.go          backend route data, addr parsing, status response builder
├── protocol.go        Minecraft VarInt, string, packet, and handshake codec
├── proxy.go           proxy lifecycle: listeners, accept, sessions, status cache
├── session.go         one client connection: status and login handling
├── status.go          backend status query, aggregation, and status JSON
├── http.go            GET /api/status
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
listener on port N
        │
        ├── read packet frame
        ├── parse handshake
        │
        ├── next state 1 (status)
        │     read status request
        │     query every configured backend in parallel
        │     write status response
        │     answer ping packets with pong
        │
        └── next state 2 or 3 (login or transfer handshake)
              read Login Start and keep the raw frame
              log the connection with the player name
              dial the backend mapped to port N
              on failure: send a login disconnect with messages.login_unreachable
              replay the original handshake and Login Start frames
              copy both directions until either side closes
```

Every public port has one fixed backend. `newProxy` only initializes the proxy and its empty server map. `run` ranges over `config.Servers` and starts one goroutine per entry that calls `proxy.newTunnel(serverConfig)`; each tunnel is built without a `Proxy` reference, derives a `serverRuntime` snapshot from the pure JSON `serverConfig` (normalized address, MOTD/favicon, global messages and capacity), binds its listener on `ip:port`, registers itself, and enters its own accept loop. A server without a `port` registers itself for status queries and returns. A connection never switches backend after accept.

`tunnel.serve` accepts connections and calls `tunnel.serveConnection`, which creates a `session` via `tunnel.newSession` with grouped `sessionServices` (logger, narrow `statusProvider`, player limiter), a `serverRuntime` copy, and the connection and buffered reader. `session` owns the parsed handshake, raw handshake frame, player name, and raw Login Start frame; its methods keep the status and login flows linear. `Proxy.run` owns tunnels, the HTTP server, and shutdown.

The original handshake frame and Login Start frame are kept and replayed to the selected backend without rebuilding them. `parseLoginStart` reads the packet ID and the player name string (up to 16 characters) so the connection log includes the attempted player name. Everything after Login Start is copied raw; Nekovia does not parse play, compression, or encryption packets.

Status and ping connections are not logged. Login connections are logged after Login Start is parsed as `remote -> server (local): login::protocol player => host`; after the backend handshake is written, the log write runs in the forwarding goroutine so it does not delay backend responses. When forwarding finishes, a disconnect line `player disconnected from server (local): login::protocol remote` is logged. Packet traffic is not logged.

## Status behavior

`tunnel.queryStatus` performs one status handshake against one tunnel's backend with a two-second deadline. `proxy.buildTunnel` prebuilds the complete status request frames once with the fixed `backendStatusProtocol` number, so a query only writes those bytes and reads the response. It also loads the optional server `motd` (raw JSON chat component) and `favicon` (file path or data URI), and fills the tunnel's `serverRuntime` snapshot with the global `max_players` capacity and messages. It reduces the backend version name to its version identifier with `versionNumber`, so `Paper 1.21.4` becomes `1.21.4` and `git-Paper-196 (MC: 1.21.4)` becomes `1.21.4`.

`statusCache` stores complete response payloads rather than backend status results: Minecraft status response packets keyed by the listener's mapped server and client protocol, and the `/api/status` JSON body. Entries expire after `statusCacheTTL` (one second), and the map is limited to `maxCachedStatusPackets` entries; expired entries are removed when their key is reclaimed or before storing a new entry when the map is full.

`session.statusResponse` and `proxy.apiStatusResponse` first call `proxy.cachedStatus` to check for a cached response. On a miss, `proxy.loadStatus` claims the key and calls `proxy.fetchStatus`, which runs `statusCache.fetchAll` to query every configured backend in parallel. `statusCache.fetch` coalesces concurrent requests for the same server into one in-flight backend query and does not retain the result after waiters return; a waiting request whose context is canceled gets an offline status immediately. `statusCache.claim` and `statusCache.finish` merge concurrent builds for the same response key, so matching waiters receive the built bytes directly. Final response bytes are cached with a fresh expiry only when the build succeeds and the request context is still active.

For a Minecraft status request, `handleStatus` calls `s.statusResponse(ctx)`: a cache hit writes the stored packet directly; a miss calls `proxy.fetchStatus` for all backend statuses, then `s.buildStatusPacket` calls `s.aggregateStatus` and `s.buildStatus` to build the packet for that session's tunnel. `session.aggregateStatus` sums the online count and merges samples over all reachable backends; `session.buildStatus` echoes the client's protocol for compatibility and uses the mapped backend for version name, description, favicon, and max, applying the global `max_players` capacity and server `motd`/`favicon` overrides. `ping_player_prefix` prefixes sample names with the `<server>::` they came from, and players are sorted by displayed name and ID. Configured metadata remains visible while the mapped backend is offline. The final packet is framed and cached for one second.

The HTTP endpoint has no listener port context and remains global. `apiStatusResponse` reuses the cached JSON body on a hit; on a miss it uses the same coalesced backend fetch and per-key build. `buildAPIStatus` sums online counts, reports the top-level `max_players` capacity as `max`, aggregates raw player names, and exposes each server's own state in `servers` with its `online_count`. Offline servers include an `error` field with `messages.status_unavailable`.

`marshalStatusResponse` keeps the final JSON inside the protocol's string limit: it drops the favicon first, then binary-searches the number of sample players that still fit. The online count is never changed.

## Configuration

`Config` (and its pure JSON `serverConfig`) is loaded with `encoding/json` and normalized before validation; derived runtime values live in `serverRuntime`. `normalize` trims server names and IPs, defaults empty server IPs to `0.0.0.0`, fills the HTTP address, the HTTP port (when enabled), and the three default messages. `validate` checks that `servers` is non-empty, server names are unique and non-empty, each server `ip` parses as an IP address, at least one server has a valid public `port`, the port is in range, the HTTP port range is valid, top-level `max_players` is not negative, and per-server `motd` is a JSON string, object or array. Port availability and conflicts between listeners are detected when the listeners are bound. `proxy.newTunnel` builds one `tunnel` per `serverConfig` with `proxy.buildTunnel` when `run` starts.

`tunnel.listen` binds each server entry's `ip:port`; HTTP has its own `http.address`/`http.port`. A server without a `port` (zero or omitted) is only visible through `/api/status`. Top-level `max_players` is the proxy-wide concurrent player capacity; login and transfer connections acquire a slot before dialing a backend and release it when the session ends, while status/ping connections do not count.

`ping_player_prefix` controls whether Minecraft status samples prefix player names with `<server>::`. It defaults to false, and the HTTP API never applies it.

`defaultConfig` builds the template used by `init`. It defines one server named `login` at `127.0.0.1:25565`, exposes it on `0.0.0.0:30500`, and includes the default messages so they are visible and editable.

`messages.login_unreachable` is sent as a login disconnect (packet `0x00` with a JSON text component) when the selected backend cannot be reached or the handshake or Login Start cannot be written. The proxy reads the client's Login Start before dialing, so the disconnect packet is not discarded on close. This is only possible before raw forwarding starts; once the backend has responded, the proxy cannot safely inject a packet.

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
- Tests start real TCP listeners for fake status and login backends, so the handshake, aggregated status with per-listener metadata, HTTP aggregation, status ping/pong, login failure, and raw forwarding paths are exercised end to end.
