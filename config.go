package main

import (
	"encoding/json"
	"fmt"
	"os"
)

const (
	defaultAddress    = "0.0.0.0"
	defaultHTTPPort   = 80
	defaultServerPort = 25565
)

type Config struct {
	Address string            `json:"address"`
	Port    int               `json:"port"`
	Login   string            `json:"login"`
	Servers map[string]string `json:"servers"`
	HTTP    HTTPConfig        `json:"http"`
}

type HTTPConfig struct {
	Enable  bool   `json:"enable"`
	Address string `json:"address"`
	Port    int    `json:"port"`
}

func loadConfig(path string) (Config, error) {
	data, err := os.ReadFile(path)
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

	return nil
}
