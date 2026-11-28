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
	Port     int               `json:"port"`
	Login    string            `json:"login"`
	Servers  map[string]string `json:"servers"`
	Domains  map[string]string `json:"domains"`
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
		Port:    defaultPort,
		Login:   "login",
		Servers: map[string]string{"login": "127.0.0.1:25565"},
		Domains: map[string]string{},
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
	if config.Port < 1 || config.Port > 65535 {
		return fmt.Errorf("invalid port: %d", config.Port)
	}

	if len(config.Servers) == 0 {
		return fmt.Errorf("no servers are configured")
	}

	if config.Login == "" {
		return fmt.Errorf("no login server is configured")
	}

	if _, ok := config.Servers[config.Login]; !ok {
		return fmt.Errorf("login server %q is not in servers", config.Login)
	}

	for name, address := range config.Servers {
		if name == "" {
			return fmt.Errorf("a server has an empty name")
		}

		if _, err := parseTarget(name, address); err != nil {
			return err
		}
	}

	if config.HTTP.Enable && (config.HTTP.Port < 1 || config.HTTP.Port > 65535) {
		return fmt.Errorf("invalid http port: %d", config.HTTP.Port)
	}

	domains := make(map[string]bool, len(config.Domains))

	for domain, server := range config.Domains {
		normalized := normalizeDomain(domain)
		if normalized == "" {
			return fmt.Errorf("a domain has an empty name")
		}

		if exists := domains[normalized]; exists {
			return fmt.Errorf("duplicate domain %q", normalized)
		}

		domains[normalized] = true

		if _, ok := config.Servers[server]; !ok {
			return fmt.Errorf("domain %q points to unknown server %q", domain, server)
		}
	}

	return nil
}
