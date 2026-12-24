package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigAppliesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{
		"servers": [
			{"name": "name1", "addr": "one.example.com", "port": 30500}
		],
		"http": {"enable": true}
	}`

	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	config, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if config.HTTP.Address != "0.0.0.0" {
		t.Fatalf("http address %q", config.HTTP.Address)
	}

	if config.HTTP.Port != 80 {
		t.Fatalf("http port %d", config.HTTP.Port)
	}

	server := config.Servers[0]
	if server.Name != "name1" || server.IP != "0.0.0.0" || server.Addr != "one.example.com" || server.Port != 30500 {
		t.Fatalf("server %+v", server)
	}

	if config.Messages.LoginUnreachable != defaultLoginUnreachable {
		t.Fatalf("login message %q", config.Messages.LoginUnreachable)
	}

	if config.Messages.StatusUnavailable != defaultStatusUnavailable {
		t.Fatalf("status message %q", config.Messages.StatusUnavailable)
	}

	if config.Messages.ProxyFull != defaultProxyFull {
		t.Fatalf("proxy full message %q", config.Messages.ProxyFull)
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	_, err := loadConfig(filepath.Join(t.TempDir(), "missing.json"))
	if err == nil {
		t.Fatal("expected an error")
	}

	if !strings.Contains(err.Error(), "nekovia init") {
		t.Fatalf("error %q does not mention init", err)
	}
}

func TestLoadConfigReadsMessages(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{
		"servers": [
			{"name": "lobby", "addr": "127.0.0.1:25565", "port": 30500}
		],
		"messages": {
			"login_unreachable": "login down",
			"status_unavailable": "status down"
		}
	}`

	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	config, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if config.Messages.LoginUnreachable != "login down" {
		t.Fatalf("login message %q", config.Messages.LoginUnreachable)
	}

	if config.Messages.StatusUnavailable != "status down" {
		t.Fatalf("status message %q", config.Messages.StatusUnavailable)
	}
}

func TestLoadConfigReadsServerDisplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{
		"max_players": 42,
		"servers": [
			{
				"name": "lobby",
				"ip": "127.0.0.1",
				"addr": "127.0.0.1:25565",
				"port": 30500,
				"motd": {"text": "Acovia", "color": "#ff8800"},
				"favicon": "data:image/png;base64,AAAA"
			}
		]
	}`

	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	config, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	server := config.Servers[0]
	if server.Name != "lobby" || server.IP != "127.0.0.1" || server.Addr != "127.0.0.1:25565" || server.Port != 30500 {
		t.Fatalf("server %+v", server)
	}
	if config.MaxPlayers != 42 || server.Favicon != "data:image/png;base64,AAAA" {
		t.Fatalf("config %+v server %+v", config, server)
	}
	if string(server.Motd) != `{"text": "Acovia", "color": "#ff8800"}` {
		t.Fatalf("motd %s", server.Motd)
	}
}

func TestLoadConfigTrimsServerNames(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{
		"servers": [
			{"name": " lobby ", "addr": "127.0.0.1:25565", "port": 30500}
		]
	}`

	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	config, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if config.Servers[0].Name != "lobby" {
		t.Fatalf("name %q", config.Servers[0].Name)
	}
}

func TestDefaultConfigTunnelsBuild(t *testing.T) {
	config := defaultConfig()
	proxy := newProxy(config)

	for _, server := range config.Servers {
		if _, err := proxy.buildTunnel(server); err != nil {
			t.Fatalf("server %q: %v", server.Name, err)
		}
	}
}

func TestWriteDefaultConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")

	if err := writeDefaultConfig(path); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["address"]; ok {
		t.Fatal("default config must not have a top-level address")
	}
	if _, ok := raw["listen"]; ok {
		t.Fatal("default config must not have a top-level listen map")
	}

	config, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if len(config.Servers) != 1 || config.Servers[0].Name != "login" || config.Servers[0].Port != defaultListenPort {
		t.Fatalf("config %+v", config)
	}

	if config.Servers[0].Addr != "127.0.0.1:25565" {
		t.Fatalf("servers %+v", config.Servers)
	}

	if config.Messages.LoginUnreachable != defaultLoginUnreachable {
		t.Fatalf("login message %q", config.Messages.LoginUnreachable)
	}

	if err := writeDefaultConfig(path); err == nil {
		t.Fatal("expected an error when the config already exists")
	}
}

func TestConfigValidation(t *testing.T) {
	tests := []struct {
		name   string
		config Config
	}{
		{
			name:   "no servers",
			config: Config{},
		},
		{
			name: "no listen ports",
			config: Config{
				Servers: []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25565"}},
			},
		},
		{
			name: "invalid listen ip",
			config: Config{
				Servers: []serverConfig{{Name: "lobby", IP: "not-an-ip", Addr: "127.0.0.1:25565", Port: 30500}},
			},
		},
		{
			name: "invalid listen port",
			config: Config{
				Servers: []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25565", Port: 70000}},
			},
		},
		{
			name: "empty server name",
			config: Config{
				Servers: []serverConfig{{Name: "  ", Addr: "127.0.0.1:25565", Port: 30500}},
			},
		},
		{
			name: "duplicate server name",
			config: Config{
				Servers: []serverConfig{
					{Name: "lobby", Addr: "127.0.0.1:25565", Port: 30500},
					{Name: "lobby", Addr: "127.0.0.1:25566", Port: 30501},
				},
			},
		},
		{
			name: "invalid http port",
			config: Config{
				Servers: []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25565", Port: 30500}},
				HTTP:    HTTPConfig{Enable: true, Port: 70000},
			},
		},
		{
			name: "negative max players",
			config: Config{
				MaxPlayers: -1,
				Servers:    []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25565", Port: 30500}},
			},
		},
		{
			name: "invalid motd component",
			config: Config{
				Servers: []serverConfig{{Name: "lobby", Addr: "127.0.0.1:25566", Port: 30500, Motd: json.RawMessage(`123`)}},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.config.normalize()

			if err := test.config.validate(); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestConfigValidationAllowsHTTPOnlyServer(t *testing.T) {
	config := Config{
		Servers: []serverConfig{
			{Name: "main", Addr: "127.0.0.1:25565", Port: 30500},
			{Name: "status-only", Addr: "127.0.0.1:25566"},
		},
	}
	config.normalize()

	if err := config.validate(); err != nil {
		t.Fatal(err)
	}
}

func TestBuildTunnelParsesBackendAddress(t *testing.T) {
	tests := []struct {
		address string
		want    string
		host    string
		port    uint16
	}{
		{address: "example.com", want: "example.com:25565", host: "example.com", port: 25565},
		{address: "example.com:25566", want: "example.com:25566", host: "example.com", port: 25566},
		{address: "[::1]:25567", want: "[::1]:25567", host: "::1", port: 25567},
		{address: "::1", want: "[::1]:25565", host: "::1", port: 25565},
	}

	for _, test := range tests {
		target, err := (&Proxy{}).buildTunnel(serverConfig{Name: "test", Addr: test.address})
		if err != nil {
			t.Fatalf("%s: %v", test.address, err)
		}

		payload, err := readPacket(bytes.NewReader(target.statusRequest))
		if err != nil {
			t.Fatalf("%s: read status request: %v", test.address, err)
		}

		handshake, err := parseHandshake(payload)
		if err != nil {
			t.Fatalf("%s: parse status request: %v", test.address, err)
		}

		if target.runtime.name != "test" || target.runtime.addr != test.want || handshake.Address != test.host || handshake.Port != test.port {
			t.Fatalf("%s: got %+v with handshake %+v", test.address, target, handshake)
		}
	}
}

func TestBuildTunnelRejectsInvalidAddresses(t *testing.T) {
	for _, address := range []string{"", "  ", ":25565", "example.com:0", "example.com:70000", "example.com:abc"} {
		if _, err := (&Proxy{}).buildTunnel(serverConfig{Name: "test", Addr: address}); err == nil {
			t.Fatalf("%q: expected an error", address)
		}
	}
}

func TestCommandRejectsUnknownArguments(t *testing.T) {
	for _, args := range [][]string{{"nope"}, {"init", "extra"}} {
		if err := command(args); err == nil {
			t.Fatalf("%v: expected an error", args)
		}
	}
}

func TestRunRejectsInvalidBackendAddress(t *testing.T) {
	for _, address := range []string{"", "  ", "127.0.0.1:70000"} {
		proxy := newProxy(Config{
			Servers: []serverConfig{{Name: "lobby", Addr: address}},
		})
		if err := proxy.run(context.Background()); err == nil {
			t.Fatalf("%q: expected an error", address)
		}
	}
}

func TestBuildTunnelLoadsFaviconFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "icon.png")
	if err := os.WriteFile(path, []byte("png-data"), 0600); err != nil {
		t.Fatal(err)
	}

	server, err := (&Proxy{}).buildTunnel(serverConfig{Name: "lobby", Addr: "127.0.0.1:25565", Favicon: path})
	if err != nil {
		t.Fatal(err)
	}

	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte("png-data"))
	if server.runtime.favicon != want {
		t.Fatalf("favicon %q", server.runtime.favicon)
	}
}
