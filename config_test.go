package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigAppliesDefaults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	data := `{
		"port": 30500,
		"login": "name1",
		"servers": {"name1": "one.example.com"},
		"http": {"enable": true}
	}`

	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}

	config, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if config.Address != "0.0.0.0" {
		t.Fatalf("address %q", config.Address)
	}

	if config.HTTP.Address != "0.0.0.0" {
		t.Fatalf("http address %q", config.HTTP.Address)
	}

	if config.HTTP.Port != 80 {
		t.Fatalf("http port %d", config.HTTP.Port)
	}

	if config.Login != "name1" {
		t.Fatalf("login %q", config.Login)
	}

	if config.Messages.LoginUnreachable != defaultLoginUnreachable {
		t.Fatalf("login message %q", config.Messages.LoginUnreachable)
	}

	if config.Messages.StatusUnavailable != defaultStatusUnavailable {
		t.Fatalf("status message %q", config.Messages.StatusUnavailable)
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
		"port": 30500,
		"login": "lobby",
		"servers": {"lobby": "127.0.0.1:25565"},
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

func TestWriteDefaultConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")

	if err := writeDefaultConfig(path); err != nil {
		t.Fatal(err)
	}

	config, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if config.Port != defaultPort || config.Login != "login" {
		t.Fatalf("config %+v", config)
	}

	if config.Servers["login"] != "127.0.0.1:25565" {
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
			name: "invalid port",
			config: Config{
				Port:    70000,
				Login:   "lobby",
				Servers: map[string]string{"lobby": "127.0.0.1:25565"},
			},
		},
		{
			name:   "no servers",
			config: Config{Port: 30500, Login: "lobby"},
		},
		{
			name: "no login",
			config: Config{
				Port:    30500,
				Servers: map[string]string{"lobby": "127.0.0.1:25565"},
			},
		},
		{
			name: "unknown login",
			config: Config{
				Port:    30500,
				Login:   "lobby",
				Servers: map[string]string{"game": "127.0.0.1:25565"},
			},
		},
		{
			name: "invalid backend port",
			config: Config{
				Port:    30500,
				Login:   "lobby",
				Servers: map[string]string{"lobby": "127.0.0.1:70000"},
			},
		},
		{
			name: "empty backend address",
			config: Config{
				Port:    30500,
				Login:   "lobby",
				Servers: map[string]string{"lobby": "  "},
			},
		},
		{
			name: "invalid http port",
			config: Config{
				Port:    30500,
				Login:   "lobby",
				Servers: map[string]string{"lobby": "127.0.0.1:25565"},
				HTTP:    HTTPConfig{Enable: true, Port: 70000},
			},
		},
		{
			name: "unknown domain server",
			config: Config{
				Port:    30500,
				Login:   "lobby",
				Servers: map[string]string{"lobby": "127.0.0.1:25565"},
				Domains: map[string]string{"play.example.com": "missing"},
			},
		},
		{
			name: "duplicate normalized domain",
			config: Config{
				Port:    30500,
				Login:   "lobby",
				Servers: map[string]string{"lobby": "127.0.0.1:25565"},
				Domains: map[string]string{
					"Play.Example.com.": "lobby",
					"play.example.com":  "lobby",
				},
			},
		},
		{
			name: "empty domain",
			config: Config{
				Port:    30500,
				Login:   "lobby",
				Servers: map[string]string{"lobby": "127.0.0.1:25565"},
				Domains: map[string]string{".": "lobby"},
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

func TestNormalizeDomain(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{input: "play.example.com", want: "play.example.com"},
		{input: "PLAY.Example.COM.", want: "play.example.com"},
		{input: "play.example.com:25565", want: "play.example.com"},
		{input: "play.example.com\x00FML", want: "play.example.com"},
		{input: "", want: ""},
	}

	for _, test := range tests {
		if got := normalizeDomain(test.input); got != test.want {
			t.Fatalf("%q: got %q, want %q", test.input, got, test.want)
		}
	}
}

func TestParseTarget(t *testing.T) {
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
		target, err := parseTarget("test", test.address)
		if err != nil {
			t.Fatalf("%s: %v", test.address, err)
		}

		if target.address != test.want || target.host != test.host || target.port != test.port {
			t.Fatalf("%s: got %+v", test.address, target)
		}
	}
}

func TestParseTargetRejectsInvalidAddresses(t *testing.T) {
	for _, address := range []string{"", "  ", ":25565", "example.com:0", "example.com:70000", "example.com:abc"} {
		if _, err := parseTarget("test", address); err == nil {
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
