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

func startTestProxyFor(t *testing.T, config Config, serverName string) (*Proxy, string) {
	t.Helper()

	proxy, err := newProxy(config)
	if err != nil {
		t.Fatal(err)
	}

	server, ok := proxy.servers[serverName]
	if !ok {
		t.Fatalf("unknown server %q", serverName)
	}

	proxy.logger = discardLogger()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)
		_ = proxy.serveListener(listener, server)
	}()

	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})

	return proxy, listener.Addr().String()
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

type fakeStatusBackend struct {
	listener     net.Listener
	version      string
	protocol     int
	online       int
	maximum      int
	sample       []Player
	description  any
	favicon      string
	handshakes   chan Handshake
	responseGate <-chan struct{}
}

func newFakeStatusBackend(t *testing.T, version string, protocol, online, maximum int, sample []Player, description any, favicon string) *fakeStatusBackend {
	t.Helper()

	return startFakeStatusBackend(t, &fakeStatusBackend{
		version:     version,
		protocol:    protocol,
		online:      online,
		maximum:     maximum,
		sample:      sample,
		description: description,
		favicon:     favicon,
	})
}

func startFakeStatusBackend(t *testing.T, backend *fakeStatusBackend) *fakeStatusBackend {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	backend.listener = listener
	backend.handshakes = make(chan Handshake, 8)

	go backend.serve()

	t.Cleanup(func() {
		_ = listener.Close()
	})

	return backend
}

func (backend *fakeStatusBackend) serve() {
	for {
		connection, err := backend.listener.Accept()
		if err != nil {
			return
		}

		go backend.handle(connection)
	}
}

func (backend *fakeStatusBackend) handle(connection net.Conn) {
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

	if _, err := readPacket(reader); err != nil {
		return
	}

	if backend.responseGate != nil {
		<-backend.responseGate
	}

	description := backend.description
	if description == nil {
		description = map[string]any{"text": "test"}
	}

	status := map[string]any{
		"version": map[string]any{
			"name":     backend.version,
			"protocol": backend.protocol,
		},
		"players": map[string]any{
			"max":    backend.maximum,
			"online": backend.online,
			"sample": backend.sample,
		},
		"description": description,
	}

	if backend.favicon != "" {
		status["favicon"] = backend.favicon
	}

	data, err := json.Marshal(status)
	if err != nil {
		return
	}

	var response bytes.Buffer
	_ = writeVarInt(&response, 0)

	if err := writeString(&response, string(data), maxStringSize); err != nil {
		return
	}

	_ = writePacket(connection, response.Bytes())
}

func (backend *fakeStatusBackend) address() string {
	return backend.listener.Addr().String()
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

func TestStatusUsesListenerTarget(t *testing.T) {
	lobby := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"},
		"data:image/png;base64,AAAA")
	game := newFakeStatusBackend(t, "Spigot 1.20.1", 763, 2, 10,
		[]Player{{Name: "Bob", ID: "b"}}, map[string]any{"text": "Game"}, "")

	_, address := startTestProxyFor(t, Config{
		Address: "127.0.0.1",
		Listen:  map[string]int{"lobby": 30500, "game": 30501},
		Servers: map[string]string{
			"lobby": lobby.address(),
			"game":  game.address(),
		},
	}, "game")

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

	if response.Version.Name != "Nekovia 1.20.1" {
		t.Fatalf("version name %q", response.Version.Name)
	}

	if response.Version.Protocol != 999 {
		t.Fatalf("version protocol %d", response.Version.Protocol)
	}

	if response.Players.Online != 5 || response.Players.Max != 10 {
		t.Fatalf("players %+v", response.Players)
	}

	if len(response.Players.Sample) != 2 || response.Players.Sample[0].Name != "Alice" || response.Players.Sample[1].Name != "Bob" {
		t.Fatalf("sample %+v", response.Players.Sample)
	}

	if string(response.Description) != `{"text":"Game"}` {
		t.Fatalf("description %s", response.Description)
	}

	if response.Favicon != "" {
		t.Fatalf("favicon %q", response.Favicon)
	}

	select {
	case handshake := <-game.handshakes:
		if handshake.Protocol != backendStatusProtocol {
			t.Fatalf("backend handshake protocol %d", handshake.Protocol)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the game server did not receive a status request")
	}

	select {
	case handshake := <-lobby.handshakes:
		if handshake.Protocol != backendStatusProtocol {
			t.Fatalf("backend handshake protocol %d", handshake.Protocol)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the login server did not receive a status request")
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
	if err != nil {
		t.Fatal(err)
	}

	if packetID != 1 {
		t.Fatalf("pong packet id %d", packetID)
	}

	var value int64
	if err := binary.Read(pongReader, binary.BigEndian, &value); err != nil {
		t.Fatal(err)
	}

	if value != 42 {
		t.Fatalf("pong value %d", value)
	}
}

func TestStatusPacketCacheSharesBackendFetch(t *testing.T) {
	release := make(chan struct{})
	backend := startFakeStatusBackend(t, &fakeStatusBackend{
		version:      "Paper 1.21.4",
		protocol:     769,
		online:       3,
		maximum:      20,
		responseGate: release,
	})

	proxy, err := newProxy(Config{Servers: map[string]string{"lobby": backend.address()}})
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	type result struct {
		packet []byte
		err    error
	}
	results := make(chan result, 2)

	for range 2 {
		go func() {
			packet, err := proxy.statusResponse(context.Background(), statusCacheKey{server: "lobby", protocol: 769})
			results <- result{packet: packet, err: err}
		}()
	}

	select {
	case <-backend.handshakes:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive a status request")
	}

	time.Sleep(20 * time.Millisecond)
	close(release)

	for range 2 {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}

		status := decodeStatusPacket(t, got.packet)
		if status.Version.Protocol != 769 || status.Players.Online != 3 {
			t.Fatalf("status %+v", status)
		}
	}

	select {
	case <-backend.handshakes:
		t.Fatal("concurrent status packets queried the backend twice")
	case <-time.After(50 * time.Millisecond):
	}

	if _, err := proxy.statusResponse(context.Background(), statusCacheKey{server: "lobby", protocol: 769}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-backend.handshakes:
		t.Fatal("cached status packet queried the backend")
	case <-time.After(50 * time.Millisecond):
	}

	packet, err := proxy.statusResponse(context.Background(), statusCacheKey{server: "lobby", protocol: 770})
	if err != nil {
		t.Fatal(err)
	}

	if status := decodeStatusPacket(t, packet); status.Version.Protocol != 770 {
		t.Fatalf("other protocol status %+v", status)
	}

	select {
	case <-backend.handshakes:
	case <-time.After(2 * time.Second):
		t.Fatal("different protocol did not query the backend")
	}

	proxy.statuses.mutex.Lock()
	for key, packet := range proxy.statuses.packets {
		packet.expiresAt = time.Now().Add(-time.Second)
		proxy.statuses.packets[key] = packet
	}
	proxy.statuses.mutex.Unlock()

	if _, err := proxy.statusResponse(context.Background(), statusCacheKey{server: "lobby", protocol: 769}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-backend.handshakes:
	case <-time.After(2 * time.Second):
		t.Fatal("expired status packet did not query the backend")
	}
}

func TestStatusFetchSharesAcrossKeys(t *testing.T) {
	release := make(chan struct{})
	backend := startFakeStatusBackend(t, &fakeStatusBackend{
		version:      "Paper 1.21.4",
		protocol:     769,
		online:       3,
		maximum:      20,
		responseGate: release,
	})

	proxy, err := newProxy(Config{Servers: map[string]string{"lobby": backend.address()}})
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	type result struct {
		protocol int32
		packet   []byte
		err      error
	}
	results := make(chan result, 2)

	for _, protocol := range []int32{769, 770} {
		go func() {
			packet, err := proxy.statusResponse(context.Background(), statusCacheKey{server: "lobby", protocol: protocol})
			results <- result{protocol: protocol, packet: packet, err: err}
		}()
	}

	select {
	case <-backend.handshakes:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive a status request")
	}

	time.Sleep(20 * time.Millisecond)
	close(release)

	for range 2 {
		got := <-results
		if got.err != nil {
			t.Fatal(got.err)
		}

		if status := decodeStatusPacket(t, got.packet); int32(status.Version.Protocol) != got.protocol || status.Players.Online != 3 {
			t.Fatalf("status %+v", status)
		}
	}

	select {
	case <-backend.handshakes:
		t.Fatal("concurrent keys queried the backend twice")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestStatusCacheFollowerStopsOnContextCancel(t *testing.T) {
	release := make(chan struct{})
	backend := startFakeStatusBackend(t, &fakeStatusBackend{
		version:      "Paper 1.21.4",
		protocol:     769,
		online:       3,
		maximum:      20,
		responseGate: release,
	})

	proxy, err := newProxy(Config{Servers: map[string]string{"lobby": backend.address()}})
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	firstDone := make(chan error, 1)

	go func() {
		_, err := proxy.statusResponse(context.Background(), statusCacheKey{server: "lobby", protocol: 769})
		firstDone <- err
	}()

	defer func() {
		close(release)

		if err := <-firstDone; err != nil {
			t.Errorf("first status packet: %v", err)
		}
	}()

	select {
	case <-backend.handshakes:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive a status request")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	packet, err := proxy.statusResponse(ctx, statusCacheKey{server: "lobby", protocol: 769})
	if err != nil {
		t.Fatal(err)
	}

	if time.Since(start) > time.Second {
		t.Fatal("canceled cache follower waited for the backend")
	}

	if status := decodeStatusPacket(t, packet); status.Players.Online != 0 {
		t.Fatalf("canceled status %+v", status)
	}

	proxy.statuses.mutex.Lock()
	_, cached := proxy.statuses.packets[statusCacheKey{server: "lobby", protocol: 769}]
	proxy.statuses.mutex.Unlock()

	if cached {
		t.Fatal("canceled status packet was cached")
	}
}

func TestStatusCacheLimitsPackets(t *testing.T) {
	var cache statusCache

	for index := range maxCachedStatusPackets {
		cache.put(statusCacheKey{protocol: int32(index)}, []byte{byte(index)})
	}

	overflow := statusCacheKey{protocol: maxCachedStatusPackets}
	cache.put(overflow, []byte("overflow"))

	if _, ok := cache.get(overflow); ok {
		t.Fatal("cache exceeded its packet limit")
	}

	cache.mutex.Lock()
	expired := cache.packets[statusCacheKey{protocol: 0}]
	expired.expiresAt = time.Now().Add(-time.Second)
	cache.packets[statusCacheKey{protocol: 0}] = expired
	cache.mutex.Unlock()

	cache.put(overflow, []byte("overflow"))

	if _, ok := cache.get(overflow); !ok {
		t.Fatal("expired packet was not evicted")
	}
}

func TestAPIStatusCacheReusesJSON(t *testing.T) {
	backend := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20, nil, nil, "")

	proxy, err := newProxy(Config{Servers: map[string]string{"lobby": backend.address()}})
	if err != nil {
		t.Fatal(err)
	}

	body, err := proxy.statusResponse(context.Background(), statusCacheKey{api: true})
	if err != nil {
		t.Fatal(err)
	}

	cached, err := proxy.statusResponse(context.Background(), statusCacheKey{api: true})
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(body, cached) {
		t.Fatalf("cached body %q, want %q", cached, body)
	}

	var status apiStatusResponse
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatal(err)
	}

	if status.Online != 3 || status.Max != 20 {
		t.Fatalf("status %+v", status)
	}

	select {
	case <-backend.handshakes:
	case <-time.After(2 * time.Second):
		t.Fatal("backend did not receive a status request")
	}

	select {
	case <-backend.handshakes:
		t.Fatal("cached API status queried the backend")
	case <-time.After(50 * time.Millisecond):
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

func TestLoginForwarding(t *testing.T) {
	backend := newFakeLoginBackend(t)

	_, address := startTestProxyFor(t, Config{
		Address: "127.0.0.1",
		Listen:  map[string]int{"lobby": 30500},
		Servers: map[string]string{"lobby": backend.address()},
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
}

func TestLogConnectionFormat(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	var logs bytes.Buffer
	proxy := &Proxy{logger: log.New(&logs, "", 0)}
	s := &session{
		proxy:  proxy,
		conn:   server,
		server: target{name: "lobby"},
		handshake: Handshake{
			Protocol:  778,
			Address:   "localhost",
			NextState: stateLogin,
		},
		playerName: "Steve",
	}

	s.logConnection()
	if got, want := logs.String(), "pipe -> lobby (pipe): login::778 Steve => localhost\n"; got != want {
		t.Fatalf("login log %q, want %q", got, want)
	}
}

func TestStatusDoesNotLogConnection(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()

	var logs bytes.Buffer
	proxy := &Proxy{
		config:  Config{Messages: Messages{StatusUnavailable: "status down"}},
		servers: map[string]target{},
		logger:  log.New(&logs, "", 0),
	}
	s := &session{
		proxy:  proxy,
		conn:   server,
		reader: bufio.NewReader(server),
		server: target{name: "lobby"},
		handshake: Handshake{
			Protocol:  778,
			Address:   "localhost",
			NextState: stateStatus,
		},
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

	s := &session{conn: server, reader: bufio.NewReader(server)}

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

	if s.playerName != "Alex" {
		t.Fatalf("player %q", s.playerName)
	}
}

func TestHTTPStatus(t *testing.T) {
	lobby := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"}, "")
	game := newFakeStatusBackend(t, "Spigot 1.20.1", 763, 2, 10,
		[]Player{{Name: "Bob", ID: "b"}}, map[string]any{"text": "Game"}, "")

	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Listen:  map[string]int{"lobby": 30500},
		Servers: map[string]string{
			"lobby":   lobby.address(),
			"game":    game.address(),
			"offline": closedAddress(t),
		},
		Messages: Messages{StatusUnavailable: "status down"},
	})
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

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

	var status apiStatusResponse
	if err := json.NewDecoder(response.Body).Decode(&status); err != nil {
		t.Fatal(err)
	}

	if status.Online != 5 || status.Max != 30 {
		t.Fatalf("totals %+v", status)
	}

	if len(status.Players) != 2 {
		t.Fatalf("players %+v", status.Players)
	}

	if !status.Servers["lobby"].Online || status.Servers["lobby"].Version != "1.21.4" {
		t.Fatalf("lobby %+v", status.Servers["lobby"])
	}

	if status.Servers["game"].Version != "1.20.1" {
		t.Fatalf("game %+v", status.Servers["game"])
	}

	if status.Servers["offline"].Online {
		t.Fatal("offline server is reported online")
	}

	if status.Servers["offline"].Players == nil {
		t.Fatal("offline players must be an empty array")
	}

	if status.Servers["offline"].Error != "status down" {
		t.Fatalf("offline error %q", status.Servers["offline"].Error)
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
		Address: "127.0.0.1",
		Listen:  map[string]int{"lobby": 30500},
		Servers: map[string]string{"lobby": closedAddress(t)},
		Messages: Messages{
			LoginUnreachable: "login is down",
		},
	}, "lobby")

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeHandshakePayload(769, "localhost", 25565, 2)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeLoginStartPayload("Steve")); err != nil {
		t.Fatal(err)
	}

	packet, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	reader := bytes.NewReader(packet)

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

	var message struct {
		Text string `json:"text"`
	}

	if err := json.Unmarshal([]byte(value), &message); err != nil {
		t.Fatal(err)
	}

	if message.Text != "login is down" {
		t.Fatalf("message %q", message.Text)
	}
}

func TestNewProxyMapsServers(t *testing.T) {
	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Listen: map[string]int{
			"login": 30500,
			"game":  30501,
		},
		Servers: map[string]string{
			"login": "127.0.0.1:25565",
			"game":  "127.0.0.1:25566",
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	if proxy.servers["login"].name != "login" || proxy.servers["login"].address != "127.0.0.1:25565" {
		t.Fatalf("login %+v", proxy.servers["login"])
	}

	if proxy.servers["game"].name != "game" || proxy.servers["game"].address != "127.0.0.1:25566" {
		t.Fatalf("game %+v", proxy.servers["game"])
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
	login := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"}, "")
	game := newFakeStatusBackend(t, "Spigot 1.20.1", 763, 2, 10,
		[]Player{{Name: "Bob", ID: "b"}}, map[string]any{"text": "Game"}, "")

	loginPort := freePort(t)
	gamePort := freePort(t)
	for gamePort == loginPort {
		gamePort = freePort(t)
	}

	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Listen:  map[string]int{"login": loginPort, "game": gamePort},
		Servers: map[string]string{
			"login": login.address(),
			"game":  game.address(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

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
	if loginStatus.Version.Name != "Nekovia 1.21.4" || loginStatus.Players.Online != 5 || loginStatus.Players.Max != 20 {
		t.Fatalf("login status %+v", loginStatus)
	}

	gameStatus := requestStatus(t, gameAddress, 769, "game.example.com")
	if gameStatus.Version.Name != "Nekovia 1.20.1" || gameStatus.Players.Online != 5 || gameStatus.Players.Max != 10 {
		t.Fatalf("game status %+v", gameStatus)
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
	lobby := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"}, "")

	minecraftPort := freePort(t)
	httpPort := freePort(t)
	for httpPort == minecraftPort {
		httpPort = freePort(t)
	}

	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Listen:  map[string]int{"lobby": minecraftPort},
		Servers: map[string]string{"lobby": lobby.address()},
		HTTP:    HTTPConfig{Enable: true, Address: "127.0.0.1", Port: httpPort},
	})
	if err != nil {
		t.Fatal(err)
	}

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

	if status.Online != 3 || status.Max != 20 {
		t.Fatalf("totals %+v", status)
	}

	entry, ok := status.Servers["lobby"]
	if !ok || !entry.Online || entry.Version != "1.21.4" || entry.OnlineCount != 3 || entry.MaxCount != 20 {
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

func TestListenServersReturnsErrorOnDuplicatePort(t *testing.T) {
	port := freePort(t)

	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Listen:  map[string]int{"login": port, "game": port},
		Servers: map[string]string{"login": "127.0.0.1:25565", "game": "127.0.0.1:25566"},
	})
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	listeners, err := proxy.listenServers()
	if err == nil {
		closeListeners(listeners)
		t.Fatal("expected an error when two servers listen on the same port")
	}
}

func TestRunReturnsErrorOnHTTPPortConflict(t *testing.T) {
	port := freePort(t)

	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Listen:  map[string]int{"lobby": port},
		Servers: map[string]string{"lobby": "127.0.0.1:25565"},
		HTTP:    HTTPConfig{Enable: true, Address: "127.0.0.1", Port: port},
	})
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	if err := proxy.run(context.Background()); err == nil {
		t.Fatal("expected an error when the HTTP port conflicts with a server port")
	}
}
