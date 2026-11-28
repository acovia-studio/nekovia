package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

const (
	configFileName = "config.json"

	defaultAddress           = "0.0.0.0"
	defaultPort              = 30500
	defaultHTTPPort          = 80
	defaultServerPort        = 25565
	defaultLoginUnreachable  = "Unable to connect to the server, please try again later."
	defaultStatusUnavailable = "Server status is temporarily unavailable."
)

type Config struct {
	Address  string            `json:"address"`
	Listen   map[string]int    `json:"listen"`
	Servers  map[string]string `json:"servers"`
	Messages Messages          `json:"messages"`
	HTTP     HTTPConfig        `json:"http"`
}

type Messages struct {
	LoginUnreachable  string `json:"login_unreachable"`
	StatusUnavailable string `json:"status_unavailable"`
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
		Address: defaultAddress,
		Listen:  map[string]int{"login": defaultPort},
		Servers: map[string]string{"login": "127.0.0.1:25565"},
		HTTP:    HTTPConfig{Address: defaultAddress, Port: defaultHTTPPort},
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
	if config.Address == "" {
		config.Address = defaultAddress
	}

	if config.HTTP.Address == "" {
		config.HTTP.Address = defaultAddress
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
}

func (config Config) validate() error {
	if len(config.Listen) == 0 {
		return fmt.Errorf("no listen ports are configured")
	}

	if len(config.Servers) == 0 {
		return fmt.Errorf("no servers are configured")
	}

	for name, address := range config.Servers {
		if name == "" {
			return fmt.Errorf("a server has an empty name")
		}

		if _, err := parseTarget(name, address); err != nil {
			return err
		}
	}

	usedPorts := make(map[int]string, len(config.Listen))

	for server, port := range config.Listen {
		if port < 1 || port > 65535 {
			return fmt.Errorf("server %q has an invalid listen port %d", server, port)
		}

		if _, ok := config.Servers[server]; !ok {
			return fmt.Errorf("listen entry %q points to an unknown server", server)
		}

		if other, ok := usedPorts[port]; ok {
			return fmt.Errorf("servers %q and %q both listen on port %d", other, server, port)
		}

		usedPorts[port] = server
	}

	if config.HTTP.Enable && (config.HTTP.Port < 1 || config.HTTP.Port > 65535) {
		return fmt.Errorf("invalid http port: %d", config.HTTP.Port)
	}

	if config.HTTP.Enable && config.HTTP.Address == config.Address {
		if server, ok := usedPorts[config.HTTP.Port]; ok {
			return fmt.Errorf("http port %d conflicts with server %q", config.HTTP.Port, server)
		}
	}

	return nil
}
