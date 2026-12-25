package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"strings"
)

const (
	configFileName = "config.json"

	defaultListenIP   = "0.0.0.0"
	defaultListenPort = 30500
	defaultHTTPPort   = 80
	defaultServerPort = 25565

	defaultDescription = "Nekovia Reverse Proxy Server"

	defaultLoginUnreachable  = "Unable to connect to the server, please try again later."
	defaultStatusUnavailable = "Server status is temporarily unavailable."
	defaultProxyFull         = "The proxy is currently full, please try again later."
	defaultAlreadyConnected  = "This player is already connected."
)

type Config struct {
	Servers          []serverConfig `json:"servers"`
	MaxPlayers       int            `json:"max_players,omitempty"`
	Messages         Messages       `json:"messages"`
	PingPlayerPrefix bool           `json:"ping_player_prefix"`
	HTTP             HTTPConfig     `json:"http"`
}

type serverConfig struct {
	Name    string          `json:"name"`
	IP      string          `json:"ip,omitempty"`
	Port    int             `json:"port,omitempty"`
	Addr    string          `json:"addr"`
	Motd    json.RawMessage `json:"motd,omitempty"`
	Favicon string          `json:"favicon,omitempty"`
}

func validateMotd(raw json.RawMessage) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	switch trimmed[0] {
	case '"', '{', '[':
		return nil
	default:
		return fmt.Errorf("motd must be a JSON string, object, or array")
	}
}

type Messages struct {
	LoginUnreachable  string `json:"login_unreachable"`
	StatusUnavailable string `json:"status_unavailable"`
	ProxyFull         string `json:"proxy_full"`
	AlreadyConnected  string `json:"already_connected"`
}

type HTTPConfig struct {
	Enable  bool   `json:"enable"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, fmt.Errorf("config file %s not found; run `nekovia init` to create one", path)
	}

	if err != nil {
		return Config{}, fmt.Errorf("read config %s: %w", path, err)
	}

	var config Config
	if err := json.Unmarshal(data, &config); err != nil {
		return Config{}, fmt.Errorf("parse config %s: %w", path, err)
	}

	config.normalize()

	if err := config.validate(); err != nil {
		return Config{}, fmt.Errorf("config %s: %w", path, err)
	}

	return config, nil
}

func defaultConfig() Config {
	config := Config{
		MaxPlayers: 20,
		Servers: []serverConfig{{
			Name: "login",
			IP:   defaultListenIP,
			Port: defaultListenPort,
			Addr: "127.0.0.1:25565",
			Motd: json.RawMessage(`{"text": "` + defaultDescription + `"}`),
		}},
		PingPlayerPrefix: true,
		HTTP:             HTTPConfig{Address: defaultListenIP, Port: defaultHTTPPort},
		Messages: Messages{
			LoginUnreachable:  defaultLoginUnreachable,
			StatusUnavailable: defaultStatusUnavailable,
			ProxyFull:         defaultProxyFull,
			AlreadyConnected:  defaultAlreadyConnected,
		},
	}

	config.normalize()

	return config
}

func writeDefaultConfig(path string) error {
	data, err := json.MarshalIndent(defaultConfig(), "", "  ")
	if err != nil {
		return fmt.Errorf("encode default config: %w", err)
	}

	data = append(data, '\n')

	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%s already exists", path)
	}

	if err != nil {
		return fmt.Errorf("create config %s: %w", path, err)
	}

	if _, err := file.Write(data); err != nil {
		file.Close()
		os.Remove(path)

		return fmt.Errorf("write config %s: %w", path, err)
	}

	if err := file.Close(); err != nil {
		os.Remove(path)

		return fmt.Errorf("close config %s: %w", path, err)
	}

	return nil
}

func (config *Config) normalize() {
	for index := range config.Servers {
		server := &config.Servers[index]
		server.Name = strings.TrimSpace(server.Name)
		server.IP = strings.TrimSpace(server.IP)

		if server.IP == "" {
			server.IP = defaultListenIP
		}
	}

	if config.HTTP.Address == "" {
		config.HTTP.Address = defaultListenIP
	}

	if config.HTTP.Enable && config.HTTP.Port == 0 {
		config.HTTP.Port = defaultHTTPPort
	}

	if config.Messages.LoginUnreachable == "" {
		config.Messages.LoginUnreachable = defaultLoginUnreachable
	}

	if config.Messages.StatusUnavailable == "" {
		config.Messages.StatusUnavailable = defaultStatusUnavailable
	}

	if config.Messages.ProxyFull == "" {
		config.Messages.ProxyFull = defaultProxyFull
	}

	if config.Messages.AlreadyConnected == "" {
		config.Messages.AlreadyConnected = defaultAlreadyConnected
	}
}

func (config Config) validate() error {
	if config.MaxPlayers < 0 {
		return fmt.Errorf("invalid max_players %d", config.MaxPlayers)
	}

	if len(config.Servers) == 0 {
		return fmt.Errorf("no servers are configured")
	}

	names := make(map[string]bool, len(config.Servers))
	listeners := 0

	for _, server := range config.Servers {
		name := strings.TrimSpace(server.Name)
		if name == "" {
			return fmt.Errorf("a server has an empty name")
		}
		if names[name] {
			return fmt.Errorf("duplicate server %q", name)
		}
		names[name] = true

		if net.ParseIP(server.IP) == nil {
			return fmt.Errorf("server %q has an invalid ip %q", name, server.IP)
		}

		if server.Port < 0 || server.Port > 65535 {
			return fmt.Errorf("server %q has an invalid listen port %d", name, server.Port)
		}
		if server.Port > 0 {
			listeners++
		}

		if err := validateMotd(server.Motd); err != nil {
			return fmt.Errorf("server %q: %w", name, err)
		}
	}

	if listeners == 0 {
		return fmt.Errorf("no listen ports are configured")
	}

	if config.HTTP.Enable {
		if config.HTTP.Port < 1 || config.HTTP.Port > 65535 {
			return fmt.Errorf("invalid http port: %d", config.HTTP.Port)
		}
	}

	return nil
}
