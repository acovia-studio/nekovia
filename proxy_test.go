package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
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

func startTestProxy(t *testing.T, config Config) (*Proxy, string) {
	t.Helper()

	proxy, err := newProxy(config)
	if err != nil {
		t.Fatal(err)
	}

	proxy.logger = discardLogger()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})

	go func() {
		defer close(done)
		_ = proxy.Serve(listener)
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
	listener    net.Listener
	version     string
	protocol    int
	online      int
	maximum     int
	sample      []Player
	description any
	favicon     string
	handshakes  chan Handshake
}

func newFakeStatusBackend(t *testing.T, version string, protocol, online, maximum int, sample []Player, description any, favicon string) *fakeStatusBackend {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	backend := &fakeStatusBackend{
		listener:    listener,
		version:     version,
		protocol:    protocol,
		online:      online,
		maximum:     maximum,
		sample:      sample,
		description: description,
		favicon:     favicon,
		handshakes:  make(chan Handshake, 8),
	}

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

	var response statusResponse
	if err := json.Unmarshal([]byte(value), &response); err != nil {
		t.Fatal(err)
	}

	return response
}

func openStatusConnection(t *testing.T, address string, protocol int32, domain string) net.Conn {
	t.Helper()

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeHandshakePayload(protocol, domain, 31337, 1)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, []byte{0}); err != nil {
		t.Fatal(err)
	}

	return connection
}

func sendPing(t *testing.T, connection net.Conn, value int64) {
	t.Helper()

	var ping bytes.Buffer
	_ = writeVarInt(&ping, 1)
	_ = binary.Write(&ping, binary.BigEndian, value)

	if err := writePacket(connection, ping.Bytes()); err != nil {
		t.Fatal(err)
	}

	pong, err := readPacket(connection)
	if err != nil {
		t.Fatal(err)
	}

	reader := bytes.NewReader(pong)

	packetID, err := readVarInt(reader)
	if err != nil {
		t.Fatal(err)
	}

	if packetID != 1 {
		t.Fatalf("pong packet id %d", packetID)
	}

	var got int64
	if err := binary.Read(reader, binary.BigEndian, &got); err != nil {
		t.Fatal(err)
	}

	if got != value {
		t.Fatalf("pong value %d, want %d", got, value)
	}
}

func TestStatusRoutesByDomain(t *testing.T) {
	lobby := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"},
		"data:image/png;base64,AAAA")
	game := newFakeStatusBackend(t, "Spigot 1.20.1", 763, 2, 10,
		[]Player{{Name: "Bob", ID: "b"}}, map[string]any{"text": "Game"}, "")

	_, address := startTestProxy(t, Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{
			"lobby": lobby.address(),
			"game":  game.address(),
		},
		Domains: map[string]string{"play.example.com": "game"},
	})

	connection := openStatusConnection(t, address, 999, "play.example.com")
	response := readStatusResponse(t, connection)

	if response.Version.Name != "Nekovia 1.20.1" {
		t.Fatalf("version name %q", response.Version.Name)
	}

	if response.Version.Protocol != 999 {
		t.Fatalf("version protocol %d", response.Version.Protocol)
	}

	if response.Players.Online != 2 || response.Players.Max != 10 {
		t.Fatalf("players %+v", response.Players)
	}

	if len(response.Players.Sample) != 1 || response.Players.Sample[0].Name != "Bob" {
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
		if handshake.Protocol != 999 {
			t.Fatalf("backend handshake protocol %d", handshake.Protocol)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the mapped server did not receive a status request")
	}

	select {
	case <-lobby.handshakes:
		t.Fatal("the login server received a mapped status request")
	default:
	}

	sendPing(t, connection, 42)
	connection.Close()

	connection = openStatusConnection(t, address, 999, "other.example.com")
	defer connection.Close()

	response = readStatusResponse(t, connection)

	if response.Version.Name != "Nekovia 1.21.4" {
		t.Fatalf("version name %q", response.Version.Name)
	}

	if response.Players.Online != 3 || response.Players.Max != 20 {
		t.Fatalf("players %+v", response.Players)
	}

	if len(response.Players.Sample) != 1 || response.Players.Sample[0].Name != "Alice" {
		t.Fatalf("sample %+v", response.Players.Sample)
	}

	if string(response.Description) != `{"text":"Lobby"}` {
		t.Fatalf("description %s", response.Description)
	}

	if response.Favicon != "data:image/png;base64,AAAA" {
		t.Fatalf("favicon %q", response.Favicon)
	}

	select {
	case handshake := <-lobby.handshakes:
		if handshake.Protocol != 999 {
			t.Fatalf("backend handshake protocol %d", handshake.Protocol)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the login server did not receive an unmatched status request")
	}

	select {
	case <-game.handshakes:
		t.Fatal("the mapped server received an unmatched status request")
	default:
	}
}

func TestBuildStatusWithLoginOffline(t *testing.T) {
	proxy := &Proxy{
		login: target{name: "lobby"},
		config: Config{
			Messages: Messages{StatusUnavailable: "status down"},
		},
	}

	servers := map[string]backendStatus{
		"lobby": {Name: "lobby"},
		"game": {
			Name:   "game",
			Online: true,
			statusResponse: statusResponse{
				Version: statusVersion{Name: "1.20.4"},
				Players: statusPlayers{
					Online: 7,
					Max:    30,
					Sample: []Player{{Name: "Bob"}},
				},
			},
		},
	}

	status := proxy.buildStatus(servers, "lobby", 47)

	if status.Version.Name != "Nekovia" {
		t.Fatalf("version name %q", status.Version.Name)
	}

	if status.Version.Protocol != 47 {
		t.Fatalf("version protocol %d", status.Version.Protocol)
	}

	if status.Players.Online != 7 || status.Players.Max != 0 {
		t.Fatalf("players %+v", status.Players)
	}

	if len(status.Players.Sample) != 1 || status.Players.Sample[0].Name != "Bob" {
		t.Fatalf("sample %+v", status.Players.Sample)
	}

	if string(status.Description) != `{"text":"status down"}` {
		t.Fatalf("description %s", status.Description)
	}
}

type fakeLoginBackend struct {
	listener   net.Listener
	handshakes chan Handshake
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

	_, address := startTestProxy(t, Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{"lobby": backend.address()},
	})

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

func TestHTTPStatus(t *testing.T) {
	lobby := newFakeStatusBackend(t, "Paper 1.21.4", 769, 3, 20,
		[]Player{{Name: "Alice", ID: "a"}}, map[string]any{"text": "Lobby"}, "")
	game := newFakeStatusBackend(t, "Spigot 1.20.1", 763, 2, 10,
		[]Player{{Name: "Bob", ID: "b"}}, map[string]any{"text": "Game"}, "")

	proxy, err := newProxy(Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{
			"lobby":   lobby.address(),
			"game":    game.address(),
			"offline": closedAddress(t),
		},
		Domains:  map[string]string{"play.example.com": "game"},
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

	if status.Online != 5 || status.Max != 20 {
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
	_, address := startTestProxy(t, Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "lobby",
		Servers: map[string]string{"lobby": closedAddress(t)},
		Messages: Messages{
			LoginUnreachable: "login is down",
		},
	})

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

	if err := writePacket(connection, []byte{0}); err != nil {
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

func openLoginConnection(t *testing.T, address, domain string) net.Conn {
	t.Helper()

	connection, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}

	if err := connection.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}

	if err := writePacket(connection, makeHandshakePayload(769, domain, 25565, 2)); err != nil {
		t.Fatal(err)
	}

	return connection
}

func TestDomainRoutesLoginConnections(t *testing.T) {
	login := newFakeLoginBackend(t)
	survival := newFakeLoginBackend(t)

	_, address := startTestProxy(t, Config{
		Address: "127.0.0.1",
		Port:    30500,
		Login:   "login",
		Servers: map[string]string{
			"login":    login.address(),
			"survival": survival.address(),
		},
		Domains: map[string]string{
			"Play.Example.com.": "survival",
		},
	})

	connection := openLoginConnection(t, address, "PLAY.EXAMPLE.COM:25565")

	select {
	case handshake := <-survival.handshakes:
		if handshake.Address != "PLAY.EXAMPLE.COM:25565" {
			t.Fatalf("forwarded address %q", handshake.Address)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the mapped server did not receive the handshake")
	}

	select {
	case <-login.handshakes:
		t.Fatal("the login server received a mapped domain")
	default:
	}

	connection.Close()

	connection = openLoginConnection(t, address, "other.example.com")
	defer connection.Close()

	select {
	case <-login.handshakes:
	case <-time.After(2 * time.Second):
		t.Fatal("the login server did not receive the unmatched handshake")
	}

	select {
	case <-survival.handshakes:
		t.Fatal("the mapped server received an unmatched domain")
	default:
	}
}
