package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func discardLogger() *log.Logger {
	return log.New(io.Discard, "", 0)
}

func populateTunnels(t *testing.T, proxy *Proxy) {
	t.Helper()

	for _, serverConfig := range proxy.config.Servers {
		tunnel, err := proxy.buildTunnel(serverConfig)
		if err != nil {
			t.Fatal(err)
		}
		if !proxy.addTunnel(tunnel) {
			t.Fatal("proxy is closed")
		}
	}
}

func newStatusSession(proxy *Proxy, name string, protocol int32) *Session {
	session := proxy.tunnel(name).newSession(nil, nil)
	session.handshake.Protocol = protocol
	return session
}

func startTunnelListener(t *testing.T, tunnel *Tunnel) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	tunnel.listener = listener
	done := make(chan struct{})

	go func() {
		defer close(done)
		_ = tunnel.serve()
	}()

	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	return listener.Addr().String()
}

func startTestProxyFor(t *testing.T, config Config, serverName string) (*Proxy, string) {
	t.Helper()

	proxy := newProxy(config)
	proxy.logger = discardLogger()
	populateTunnels(t, proxy)

	server := proxy.tunnel(serverName)
	if server == nil {
		t.Fatalf("unknown server %q", serverName)
	}

	return proxy, startTunnelListener(t, server)
}

func closedAddress(t *testing.T) string {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	address := listener.Addr().String()
	_ = listener.Close()

	return address
}

// recordingListener reports unexpected backend connections without serving anything.
func recordingListener(t *testing.T) (string, <-chan struct{}) {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	connections := make(chan struct{}, 16)

	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			connections <- struct{}{}
			_ = connection.Close()
		}
	}()

	t.Cleanup(func() {
		_ = listener.Close()
	})

	return listener.Addr().String(), connections
}

func readStatusResponse(t *testing.T, connection net.Conn) statusResponse {
	t.Helper()

	payload, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	return parseStatusPayload(t, payload)
}

func decodeStatusPacket(t *testing.T, packet []byte) statusResponse {
	t.Helper()

	payload, err := readPacket(bytes.NewReader(packet))
	if err != nil {
		t.Fatal(err)
	}

	return parseStatusPayload(t, payload)
}

func parseStatusPayload(t *testing.T, payload []byte) statusResponse {
	t.Helper()

	reader := bytes.NewReader(payload)

	packetID, err := readVarInt(reader)
	if err != nil {
		t.Fatal(err)
	}

	if packetID != 0 {
		t.Fatalf("packet id %d", packetID)
	}

	value, err := readString(reader, maxStringSize)
	if err != nil {
		t.Fatal(err)
	}

	var response statusResponse
	if err := json.Unmarshal([]byte(value), &response); err != nil {
		t.Fatal(err)
	}

	return response
}

func TestStatusUsesConfiguredMetadataAndRouterPaths(t *testing.T) {
	backend, backendConnections := recordingListener(t)

	proxy, address := startTestProxyFor(t, Config{
		MaxPlayers: 3,
		Servers: []serverConfig{
			{
				Name:    "lobby",
				Addr:    backend,
				Motd:    json.RawMessage(`{"text":"Lobby"}`),
				Favicon: "data:image/png;base64,AAAA",
			},
			{Name: "game", Addr: backend},
		},
		Messages: Messages{StatusUnavailable: "status down"},
	}, "lobby")

	addTestPlayer(t, proxy, "lobby", "Alice")
	addTestPlayer(t, proxy, "game", "Bob")

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeHandshakePayload(999, "survival.example.net", 31337, 1)); err != nil {
		t.Fatal(err)
	}
	if err := writePacket(connection, []byte{0}); err != nil {
		t.Fatal(err)
	}

	response := readStatusResponse(t, connection)

	if response.Version.Name != "Nekovia" || response.Version.Protocol != 999 {
		t.Fatalf("version %+v", response.Version)
	}
	if response.Players.Online != 2 || response.Players.Max != 3 {
		t.Fatalf("players %+v", response.Players)
	}
	if len(response.Players.Sample) != 2 ||
		response.Players.Sample[0] != (Player{Name: "Alice", ID: zeroUUID}) ||
		response.Players.Sample[1] != (Player{Name: "Bob", ID: zeroUUID}) {
		t.Fatalf("sample %+v", response.Players.Sample)
	}
	if string(response.Description) != `{"text":"Lobby"}` {
		t.Fatalf("description %s", response.Description)
	}
	if response.Favicon != "data:image/png;base64,AAAA" {
		t.Fatalf("favicon %q", response.Favicon)
	}

	var ping bytes.Buffer
	_ = writeVarInt(&ping, 1)
	_ = binary.Write(&ping, binary.BigEndian, int64(42))
	if err := writePacket(connection, ping.Bytes()); err != nil {
		t.Fatal(err)
	}

	pong, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	pongReader := bytes.NewReader(pong)
	packetID, err := readVarInt(pongReader)
	if err != nil || packetID != 1 {
		t.Fatalf("pong packet id %d err %v", packetID, err)
	}

	var value int64
	if err := binary.Read(pongReader, binary.BigEndian, &value); err != nil {
		t.Fatal(err)
	}
	if value != 42 {
		t.Fatalf("pong value %d", value)
	}

	select {
	case <-backendConnections:
		t.Fatal("status request connected to the backend")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStatusPacketCacheReusesAndExpires(t *testing.T) {
	proxy := newProxy(Config{
		Servers:  []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25565"}},
		Messages: Messages{StatusUnavailable: "status down"},
	})
	proxy.logger = discardLogger()
	populateTunnels(t, proxy)

	packet, err := newStatusSession(proxy, "lobby", 769).statusResponse()
	if err != nil {
		t.Fatal(err)
	}
	if status := decodeStatusPacket(t, packet); status.Players.Online != 0 {
		t.Fatalf("initial status %+v", status)
	}

	addTestPlayer(t, proxy, "lobby", "Alice")

	cached, err := newStatusSession(proxy, "lobby", 769).statusResponse()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cached, packet) {
		t.Fatal("cached status packet was rebuilt before expiry")
	}

	proxy.statuses.mutex.Lock()
	for key, entry := range proxy.statuses.packets {
		entry.expiresAt = time.Now().Add(-time.Second)
		proxy.statuses.packets[key] = entry
	}
	proxy.statuses.mutex.Unlock()

	rebuilt, err := newStatusSession(proxy, "lobby", 769).statusResponse()
	if err != nil {
		t.Fatal(err)
	}
	status := decodeStatusPacket(t, rebuilt)
	if status.Players.Online != 1 || len(status.Players.Sample) != 1 || status.Players.Sample[0].Name != "Alice" {
		t.Fatalf("rebuilt status %+v", status)
	}

	differentProtocol, err := newStatusSession(proxy, "lobby", 770).statusResponse()
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeStatusPacket(t, differentProtocol); got.Version.Protocol != 770 {
		t.Fatalf("different protocol status %+v", got)
	}
}

func TestStatusCacheLimitsPackets(t *testing.T) {
	var cache statusCache

	for index := range maxCachedStatusPackets {
		cache.put(statusCacheKey{server: fmt.Sprintf("server-%d", index)}, []byte{byte(index)})
	}

	overflow := statusCacheKey{server: "overflow"}
	cache.put(overflow, []byte("overflow"))

	if _, ok := cache.get(overflow); ok {
		t.Fatal("cache exceeded its packet limit")
	}

	expiredKey := statusCacheKey{server: "server-0"}

	cache.mutex.Lock()
	expired := cache.packets[expiredKey]
	expired.expiresAt = time.Now().Add(-time.Second)
	cache.packets[expiredKey] = expired
	cache.mutex.Unlock()

	cache.put(overflow, []byte("overflow"))

	if _, ok := cache.get(overflow); !ok {
		t.Fatal("expired packet was not evicted")
	}
}

func TestAPIStatusUsesRouterAndTunnelMetadata(t *testing.T) {
	backend, backendConnections := recordingListener(t)

	proxy := newProxy(Config{
		MaxPlayers:       25,
		PingPlayerPrefix: true,
		Servers: []serverConfig{
			{Name: "lobby", Addr: backend, Motd: json.RawMessage(`"Lobby"`)},
			{Name: "game", Addr: backend},
			{Name: "status-only", Addr: backend},
		},
		Messages: Messages{StatusUnavailable: "status down"},
	})
	proxy.logger = discardLogger()
	populateTunnels(t, proxy)

	addTestPlayer(t, proxy, "lobby", "Carol")
	addTestPlayer(t, proxy, "lobby", "Alice")
	addTestPlayer(t, proxy, "game", "Bob")

	body, err := proxy.apiStatusResponse()
	if err != nil {
		t.Fatal(err)
	}

	var status apiStatusResponse
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatal(err)
	}

	if status.Online != 3 || status.Max != 25 {
		t.Fatalf("totals %+v", status)
	}
	if len(status.Players) != 3 || status.Players[0].Name != "Alice" || status.Players[1].Name != "Bob" || status.Players[2].Name != "Carol" {
		t.Fatalf("players %+v", status.Players)
	}

	lobby := status.Servers["lobby"]
	if !lobby.Online || lobby.OnlineCount != 2 || len(lobby.Players) != 2 || lobby.Players[0].Name != "Alice" || lobby.Players[1].Name != "Carol" {
		t.Fatalf("lobby %+v", lobby)
	}

	if game := status.Servers["game"]; !game.Online || game.OnlineCount != 1 || len(game.Players) != 1 {
		t.Fatalf("game %+v", game)
	}

	statusOnly := status.Servers["status-only"]
	if !statusOnly.Online || statusOnly.OnlineCount != 0 || statusOnly.Players == nil {
		t.Fatalf("status-only %+v", statusOnly)
	}

	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatal(err)
	}
	var rawServers map[string]map[string]json.RawMessage
	if err := json.Unmarshal(raw["servers"], &rawServers); err != nil {
		t.Fatal(err)
	}
	for _, removed := range []string{"version", "protocol", "error"} {
		if _, exists := rawServers["lobby"][removed]; exists {
			t.Fatalf("unexpected %q field in API server status", removed)
		}
	}

	addTestPlayer(t, proxy, "game", "Dave")

	cached, err := proxy.apiStatusResponse()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(cached, body) {
		t.Fatal("API status was rebuilt before expiry")
	}

	proxy.statuses.mutex.Lock()
	for key, entry := range proxy.statuses.packets {
		entry.expiresAt = time.Now().Add(-time.Second)
		proxy.statuses.packets[key] = entry
	}
	proxy.statuses.mutex.Unlock()

	updatedBody, err := proxy.apiStatusResponse()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(updatedBody, &status); err != nil {
		t.Fatal(err)
	}
	if status.Online != 4 || status.Servers["game"].OnlineCount != 2 {
		t.Fatalf("updated status %+v", status)
	}

	select {
	case <-backendConnections:
		t.Fatal("HTTP status connected to the backend")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestRouterRejectsDuplicateAndRespectsCapacity(t *testing.T) {
	router := newRouter(1)

	first := &Session{PlayerName: "Alice"}
	if err := router.register(first); err != nil {
		t.Fatal(err)
	}

	duplicate := &Session{PlayerName: "Alice"}
	if err := router.register(duplicate); err != errPlayerAlreadyConnected {
		t.Fatalf("duplicate error %v", err)
	}

	second := &Session{PlayerName: "Bob"}
	if err := router.register(second); err != errProxyFull {
		t.Fatalf("capacity error %v", err)
	}

	router.unregister(duplicate)
	if len(router.snapshot()) != 1 {
		t.Fatal("a different session unregistered the active player")
	}

	router.unregister(first)
	if err := router.register(second); err != nil {
		t.Fatalf("slot was not released: %v", err)
	}
}

type fakeLoginBackend struct {
	listener   net.Listener
	handshakes chan Handshake
	players    chan string
}

func newFakeLoginBackend(t *testing.T) *fakeLoginBackend {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	backend := &fakeLoginBackend{
		listener:   listener,
		handshakes: make(chan Handshake, 4),
		players:    make(chan string, 4),
	}

	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}

			go backend.handle(connection)
		}
	}()

	t.Cleanup(func() {
		_ = listener.Close()
	})

	return backend
}

func (backend *fakeLoginBackend) handle(connection net.Conn) {
	defer connection.Close()

	reader := bufio.NewReader(connection)

	payload, err := readPacket(reader)
	if err != nil {
		return
	}

	handshake, err := parseHandshake(payload)
	if err != nil {
		return
	}

	select {
	case backend.handshakes <- handshake:
	default:
	}

	login, err := readPacket(reader)
	if err != nil {
		return
	}

	name, err := parseLoginStart(login)
	if err != nil {
		return
	}

	select {
	case backend.players <- name:
	default:
	}

	if _, err := connection.Write([]byte("world")); err != nil {
		return
	}

	_, _ = io.Copy(connection, reader)
}

func (backend *fakeLoginBackend) address() string {
	return backend.listener.Addr().String()
}

func openLogin(t *testing.T, address, name string) net.Conn {
	t.Helper()

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		connection.Close()
		t.Fatal(err)
	}

	var frame bytes.Buffer
	payload := makeHandshakePayload(769, "localhost", 25565, 2)
	_ = writeVarInt(&frame, int32(len(payload)))
	frame.Write(payload)
	_ = writePacket(&frame, makeLoginStartPayload(name))

	if _, err := connection.Write(frame.Bytes()); err != nil {
		connection.Close()
		t.Fatal(err)
	}

	return connection
}

func readLoginDisconnect(t *testing.T, connection net.Conn) string {
	t.Helper()

	packet, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	reader := bytes.NewReader(packet)
	packetID, err := readVarInt(reader)
	if err != nil || packetID != 0 {
		t.Fatalf("disconnect packet id %d err %v", packetID, err)
	}

	value, err := readString(reader, maxStringSize)
	if err != nil {
		t.Fatal(err)
	}

	var message struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal([]byte(value), &message); err != nil {
		t.Fatal(err)
	}

	return message.Text
}

func TestLoginForwarding(t *testing.T) {
	backend := newFakeLoginBackend(t)

	proxy, address := startTestProxyFor(t, Config{
		Servers: []serverConfig{{Name: "lobby", Addr: backend.address()}},
	}, "lobby")

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	payload := makeHandshakePayload(769, "localhost", 25565, 2)

	var frame bytes.Buffer
	_ = writeVarInt(&frame, int32(len(payload)))
	frame.Write(payload)
	_ = writePacket(&frame, makeLoginStartPayload("Steve"))
	frame.WriteString("hello")

	if _, err := connection.Write(frame.Bytes()); err != nil {
		t.Fatal(err)
	}

	select {
	case handshake := <-backend.handshakes:
		if handshake.NextState != 2 {
			t.Fatalf("next state %d", handshake.NextState)
		}

		if handshake.Address != "localhost" {
			t.Fatalf("address %q", handshake.Address)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the login server did not receive the handshake")
	}

	select {
	case name := <-backend.players:
		if name != "Steve" {
			t.Fatalf("player %q", name)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the login server did not receive Login Start")
	}

	buffer := make([]byte, 10)
	if _, err := io.ReadFull(connection, buffer); err != nil {
		t.Fatal(err)
	}

	if string(buffer) != "worldhello" {
		t.Fatalf("got %q", buffer)
	}

	if _, err := connection.Write([]byte("again")); err != nil {
		t.Fatal(err)
	}

	buffer = make([]byte, 5)
	if _, err := io.ReadFull(connection, buffer); err != nil {
		t.Fatal(err)
	}

	if string(buffer) != "again" {
		t.Fatalf("got %q", buffer)
	}

	if sessions := proxy.Router.snapshot(); len(sessions) != 1 || sessions[0].PlayerName != "Steve" {
		t.Fatalf("router sessions %+v", sessions)
	}
	if sessions := proxy.tunnel("lobby").sessionSnapshot(); len(sessions) != 1 {
		t.Fatalf("tunnel sessions %d", len(sessions))
	}
}

func TestLoginRejectsDuplicatePlayerAndReleasesOnDisconnect(t *testing.T) {
	firstBackend := newFakeLoginBackend(t)
	secondBackend := newFakeLoginBackend(t)

	proxy := newProxy(Config{
		Messages: Messages{
			AlreadyConnected: "already here",
			ProxyFull:        "proxy full",
		},
		Servers: []serverConfig{
			{Name: "login", Addr: firstBackend.address()},
			{Name: "game", Addr: secondBackend.address()},
		},
	})
	proxy.logger = discardLogger()
	populateTunnels(t, proxy)

	loginAddress := startTunnelListener(t, proxy.tunnel("login"))
	gameAddress := startTunnelListener(t, proxy.tunnel("game"))

	first := openLogin(t, loginAddress, "Steve")
	defer first.Close()

	buffer := make([]byte, 5)
	if _, err := io.ReadFull(first, buffer); err != nil {
		t.Fatal(err)
	}
	if string(buffer) != "world" {
		t.Fatalf("first login got %q", buffer)
	}
	<-firstBackend.handshakes
	<-firstBackend.players

	second := openLogin(t, gameAddress, "Steve")
	defer second.Close()

	if message := readLoginDisconnect(t, second); message != "already here" {
		t.Fatalf("duplicate message %q", message)
	}

	select {
	case <-secondBackend.handshakes:
		t.Fatal("duplicate player reached the second backend")
	case <-time.After(50 * time.Millisecond):
	}

	_ = first.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if len(proxy.Router.snapshot()) == 0 && len(proxy.tunnel("login").sessionSnapshot()) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("player was not released after disconnect")
		}
		time.Sleep(10 * time.Millisecond)
	}

	third := openLogin(t, gameAddress, "Steve")
	defer third.Close()

	if _, err := io.ReadFull(third, buffer); err != nil {
		t.Fatal(err)
	}
	if string(buffer) != "world" {
		t.Fatalf("re-login got %q", buffer)
	}
}

func TestLoginEnforcesMaxPlayers(t *testing.T) {
	backend := newFakeLoginBackend(t)

	_, address := startTestProxyFor(t, Config{
		MaxPlayers: 1,
		Messages: Messages{
			ProxyFull: "proxy is full",
		},
		Servers: []serverConfig{{Name: "lobby", Addr: backend.address()}},
	}, "lobby")

	first := openLogin(t, address, "Steve")
	defer first.Close()

	buffer := make([]byte, 5)
	if _, err := io.ReadFull(first, buffer); err != nil {
		t.Fatal(err)
	}
	if string(buffer) != "world" {
		t.Fatalf("first login got %q", buffer)
	}

	<-backend.handshakes
	<-backend.players

	second := openLogin(t, address, "Alex")
	defer second.Close()

	if message := readLoginDisconnect(t, second); message != "proxy is full" {
		t.Fatalf("disconnect message %q", message)
	}

	select {
	case name := <-backend.players:
		t.Fatalf("backend received rejected player %q", name)
	case <-time.After(50 * time.Millisecond):
	}

	_ = first.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		third, err := net.Dial("tcp", address)
		if err == nil {
			_ = third.SetDeadline(time.Now().Add(2 * time.Second))
			var frame bytes.Buffer
			payload := makeHandshakePayload(769, "localhost", 25565, 2)
			_ = writeVarInt(&frame, int32(len(payload)))
			frame.Write(payload)
			_ = writePacket(&frame, makeLoginStartPayload("Alex"))
			_, _ = third.Write(frame.Bytes())

			readBuffer := make([]byte, 5)
			if _, readErr := io.ReadFull(third, readBuffer); readErr == nil && string(readBuffer) == "world" {
				_ = third.Close()
				break
			}
			_ = third.Close()
		}
		if time.Now().After(deadline) {
			t.Fatal("player slot was not released")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestLogConnectionFormat(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	var logs bytes.Buffer
	s := &Session{
		proxy:   &Proxy{logger: log.New(&logs, "", 0)},
		Backend: Backend{Name: "lobby"},
		conn:    server,
		handshake: Handshake{
			Protocol:  778,
			Address:   "localhost",
			NextState: stateLogin,
		},
		PlayerName: "Steve",
	}

	s.logConnection()
	if got, want := logs.String(), "pipe -> lobby (pipe): login::778 Steve => localhost\n"; got != want {
		t.Fatalf("login log %q, want %q", got, want)
	}
}

func TestLogDisconnectFormat(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	var logs bytes.Buffer
	s := &Session{
		proxy:   &Proxy{logger: log.New(&logs, "", 0)},
		Backend: Backend{Name: "lobby"},
		conn:    server,
		handshake: Handshake{
			Protocol: 778,
		},
		PlayerName: "Steve",
	}

	s.logDisconnect()
	if got, want := logs.String(), "Steve disconnected from lobby (pipe): login::778 pipe\n"; got != want {
		t.Fatalf("disconnect log %q, want %q", got, want)
	}
}

func TestStatusDoesNotLogConnection(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	var logs bytes.Buffer
	proxy := newProxy(Config{Messages: Messages{StatusUnavailable: "status down"}})
	proxy.logger = log.New(&logs, "", 0)
	serverTunnel, err := proxy.buildTunnel(serverConfig{Name: "lobby", Addr: "127.0.0.1:1"})
	if err != nil {
		t.Fatal(err)
	}
	if !proxy.addTunnel(serverTunnel) {
		t.Fatal("proxy is closed")
	}
	s := serverTunnel.newSession(server, bufio.NewReader(server))
	s.handshake = Handshake{
		Protocol:  778,
		Address:   "localhost",
		NextState: stateStatus,
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		s.handleStatus()
	}()

	if err := writePacket(client, []byte{0}); err != nil {
		t.Fatal(err)
	}
	if _, err := readPacket(client); err != nil {
		t.Fatal(err)
	}

	_ = client.Close()
	<-done

	if logs.Len() != 0 {
		t.Fatalf("status connection logged %q", logs.String())
	}
}

func TestReadLoginStartKeepsRawFrame(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	s := &Session{
		conn:   server,
		reader: bufio.NewReader(server),
	}

	var frame bytes.Buffer
	if err := writePacket(&frame, makeLoginStartPayload("Alex")); err != nil {
		t.Fatal(err)
	}

	go func() {
		_, _ = client.Write(frame.Bytes())
	}()

	gotFrame, err := s.readLoginStart()
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(gotFrame, frame.Bytes()) {
		t.Fatalf("frame %x, want %x", gotFrame, frame.Bytes())
	}

	if s.PlayerName != "Alex" {
		t.Fatalf("player %q", s.PlayerName)
	}
}

func TestHTTPStatus(t *testing.T) {
	proxy := newProxy(Config{
		MaxPlayers:       25,
		PingPlayerPrefix: true,
		Servers: []serverConfig{
			{Name: "lobby", Addr: "127.0.0.1:25565"},
			{Name: "game", Addr: "127.0.0.1:25566"},
			{Name: "status-only", Addr: "127.0.0.1:25567"},
		},
		Messages: Messages{StatusUnavailable: "status down"},
	})
	proxy.logger = discardLogger()
	populateTunnels(t, proxy)

	addTestPlayer(t, proxy, "lobby", "Alice")
	addTestPlayer(t, proxy, "game", "Bob")

	server := httptest.NewServer(proxy.httpHandler())
	defer server.Close()

	response, err := http.Get(server.URL + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		t.Fatalf("status %d", response.StatusCode)
	}
	if response.Header.Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("content type %q", response.Header.Get("Content-Type"))
	}
	if response.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("access-control-allow-origin %q", response.Header.Get("Access-Control-Allow-Origin"))
	}

	var status apiStatusResponse
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}

	if status.Online != 2 || status.Max != 25 {
		t.Fatalf("totals %+v", status)
	}
	if len(status.Players) != 2 || status.Players[0].Name != "Alice" || status.Players[1].Name != "Bob" {
		t.Fatalf("players %+v", status.Players)
	}
	if lobby := status.Servers["lobby"]; !lobby.Online || lobby.OnlineCount != 1 || len(lobby.Players) != 1 || lobby.Players[0].Name != "Alice" {
		t.Fatalf("lobby %+v", lobby)
	}
	if statusOnly := status.Servers["status-only"]; !statusOnly.Online || statusOnly.Players == nil {
		t.Fatalf("status-only %+v", statusOnly)
	}

	missing, err := http.Get(server.URL + "/api/unknown")
	if err != nil {
		t.Fatal(err)
	}
	defer missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown status %d", missing.StatusCode)
	}

	invalid, err := http.Post(server.URL+"/api/status", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer invalid.Body.Close()
	if invalid.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("post status %d", invalid.StatusCode)
	}
}

func TestLoginUnreachableSendsConfiguredMessage(t *testing.T) {
	_, address := startTestProxyFor(t, Config{
		Servers: []serverConfig{{Name: "lobby", Addr: closedAddress(t)}},
		Messages: Messages{
			LoginUnreachable: "login is down",
		},
	}, "lobby")

	connection := openLogin(t, address, "Steve")
	defer connection.Close()

	if message := readLoginDisconnect(t, connection); message != "login is down" {
		t.Fatalf("message %q", message)
	}
}

func TestNewTunnelRegistersServers(t *testing.T) {
	proxy := newProxy(Config{
		Servers: []serverConfig{
			{Name: "login", Addr: "127.0.0.1:25565"},
			{Name: "game", Addr: "127.0.0.1:25566"},
		},
	})

	for _, serverConfig := range proxy.config.Servers {
		if err := proxy.newTunnel(serverConfig); err != nil {
			t.Fatal(err)
		}
	}

	if login := proxy.tunnel("login"); login == nil || login.backend.Name != "login" || login.backend.Addr != "127.0.0.1:25565" {
		t.Fatalf("login %+v", login)
	}
	if game := proxy.tunnel("game"); game == nil || game.backend.Name != "game" || game.backend.Addr != "127.0.0.1:25566" {
		t.Fatalf("game %+v", game)
	}
	if len(proxy.Tunnels) != 2 {
		t.Fatalf("tunnels %d", len(proxy.Tunnels))
	}
}

func freePort(t *testing.T) int {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	return port
}

func waitForListener(t *testing.T, address string, done <-chan error) {
	t.Helper()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		connection, err := net.DialTimeout("tcp", address, 50*time.Millisecond)
		if err == nil {
			_ = connection.Close()
			return
		}

		select {
		case err := <-done:
			t.Fatalf("run returned before listening: %v", err)
		default:
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("listener %s did not start", address)
}

func requestStatus(t *testing.T, address string, protocol int32, host string) statusResponse {
	t.Helper()

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeHandshakePayload(protocol, host, 25565, 1)); err != nil {
		t.Fatal(err)
	}
	if err := writePacket(connection, []byte{0}); err != nil {
		t.Fatal(err)
	}

	return readStatusResponse(t, connection)
}

func TestRunRoutesEachPort(t *testing.T) {
	backend, backendConnections := recordingListener(t)

	loginPort := freePort(t)
	gamePort := freePort(t)
	for gamePort == loginPort {
		gamePort = freePort(t)
	}

	proxy := newProxy(Config{
		MaxPlayers: 5,
		Servers: []serverConfig{
			{Name: "login", Addr: backend, Port: loginPort, Motd: json.RawMessage(`"Login"`)},
			{Name: "game", Addr: backend, Port: gamePort, Motd: json.RawMessage(`"Game"`)},
		},
		Messages: Messages{StatusUnavailable: "status down"},
	})
	proxy.logger = discardLogger()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- proxy.run(ctx)
	}()

	loginAddress := fmt.Sprintf("127.0.0.1:%d", loginPort)
	gameAddress := fmt.Sprintf("127.0.0.1:%d", gamePort)
	waitForListener(t, loginAddress, done)
	waitForListener(t, gameAddress, done)

	loginStatus := requestStatus(t, loginAddress, 769, "login.example.com")
	if loginStatus.Version.Name != "Nekovia" || loginStatus.Version.Protocol != 769 || loginStatus.Players.Online != 0 || loginStatus.Players.Max != 5 || string(loginStatus.Description) != `"Login"` {
		t.Fatalf("login status %+v", loginStatus)
	}

	gameStatus := requestStatus(t, gameAddress, 769, "game.example.com")
	if gameStatus.Version.Name != "Nekovia" || string(gameStatus.Description) != `"Game"` {
		t.Fatalf("game status %+v", gameStatus)
	}

	select {
	case <-backendConnections:
		t.Fatal("status requests connected to the backend")
	case <-time.After(50 * time.Millisecond):
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not stop")
	}
}

func TestRunServesHTTPAndShutsDown(t *testing.T) {
	minecraftPort := freePort(t)
	httpPort := freePort(t)
	for httpPort == minecraftPort {
		httpPort = freePort(t)
	}

	proxy := newProxy(Config{
		MaxPlayers: 42,
		Servers:    []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25565", Port: minecraftPort}},
		HTTP:       HTTPConfig{Enable: true, Address: "127.0.0.1", Port: httpPort},
	})
	proxy.logger = discardLogger()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- proxy.run(ctx)
	}()

	minecraftAddress := fmt.Sprintf("127.0.0.1:%d", minecraftPort)
	httpAddress := fmt.Sprintf("127.0.0.1:%d", httpPort)
	waitForListener(t, minecraftAddress, done)
	waitForListener(t, httpAddress, done)

	addTestPlayer(t, proxy, "lobby", "Alice")

	response, err := http.Get("http://" + httpAddress + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		t.Fatalf("status %d", response.StatusCode)
	}

	var status apiStatusResponse
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}

	if status.Online != 1 || status.Max != 42 {
		t.Fatalf("totals %+v", status)
	}

	entry, ok := status.Servers["lobby"]
	if !ok || !entry.Online || entry.OnlineCount != 1 || len(entry.Players) != 1 || entry.Players[0].Name != "Alice" {
		t.Fatalf("lobby %+v", entry)
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("run did not stop")
	}
}

func TestRunReturnsErrorOnDuplicatePort(t *testing.T) {
	port := freePort(t)

	proxy := newProxy(Config{
		Servers: []serverConfig{
			{Name: "login", Addr: "127.0.0.1:25565", Port: port},
			{Name: "game", Addr: "127.0.0.1:25566", Port: port},
		},
	})
	proxy.logger = discardLogger()

	if err := proxy.run(context.Background()); err == nil {
		t.Fatal("expected an error when two servers listen on the same port")
	}
}

func TestRunReturnsErrorOnHTTPPortConflict(t *testing.T) {
	port := freePort(t)

	proxy := newProxy(Config{
		Servers: []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25565", Port: port}},
		HTTP:    HTTPConfig{Enable: true, Address: "127.0.0.1", Port: port},
	})
	proxy.logger = discardLogger()

	if err := proxy.run(context.Background()); err == nil {
		t.Fatal("expected an error when the HTTP port conflicts with a server port")
	}
}
