package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

const maxHostnameLength = 255

type tunnel struct {
	listener          net.Listener
	name              string
	ip                string
	port              int
	addr              string // host:port used for dialing
	statusRequest     []byte // prebuilt handshake + status request frames
	motd              json.RawMessage
	maxPlayers        int
	favicon           string
	pingPlayerPrefix  bool
	statusUnavailable string
}

func (proxy *Proxy) buildTunnel(config serverConfig) (*tunnel, error) {
	name := config.Name
	addr := strings.TrimSpace(config.Addr)
	if addr == "" {
		return nil, fmt.Errorf("server %q has no address", name)
	}

	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		host, portText = addr, strconv.Itoa(defaultServerPort)
	}

	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")

	if host == "" {
		return nil, fmt.Errorf("server %q has no host", name)
	}

	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("server %q has an invalid port %q", name, portText)
	}

	var motd json.RawMessage
	if trimmed := bytes.TrimSpace(config.Motd); len(trimmed) > 0 {
		motd = append(json.RawMessage(nil), trimmed...)
	}

	favicon, err := loadFavicon(config.Favicon)
	if err != nil {
		return nil, fmt.Errorf("server %q: %w", name, err)
	}

	ip := strings.TrimSpace(config.IP)
	if ip == "" {
		ip = defaultListenIP
	}

	return &tunnel{
		name:              name,
		ip:                ip,
		port:              config.Port,
		addr:              net.JoinHostPort(host, strconv.Itoa(port)),
		statusRequest:     buildStatusRequest(host, uint16(port)),
		motd:              motd,
		maxPlayers:        config.MaxPlayers,
		favicon:           favicon,
		pingPlayerPrefix:  proxy.config.PingPlayerPrefix,
		statusUnavailable: proxy.config.Messages.StatusUnavailable,
	}, nil
}

func (proxy *Proxy) newTunnel(config serverConfig) error {
	tunnel, err := proxy.buildTunnel(config)
	if err != nil {
		return err
	}

	if config.Port == 0 {
		proxy.addTunnel(tunnel)
		return nil
	}

	if err := tunnel.listen(); err != nil {
		return err
	}

	if !proxy.addTunnel(tunnel) {
		tunnel.close()
		return nil
	}

	proxy.logger.Printf("listening on %s -> %s", tunnel.listener.Addr(), tunnel.name)

	return proxy.serveTunnel(tunnel)
}

func loadFavicon(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", nil
	}
	if strings.HasPrefix(value, "data:image/png;base64,") {
		return value, nil
	}

	data, err := os.ReadFile(value)
	if err != nil {
		return "", fmt.Errorf("read favicon %q: %w", value, err)
	}

	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data), nil
}

func (tunnel *tunnel) listen() error {
	address := net.JoinHostPort(tunnel.ip, strconv.Itoa(tunnel.port))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	tunnel.listener = listener

	return nil
}

func (tunnel *tunnel) close() {
	if tunnel.listener != nil {
		tunnel.listener.Close()
	}
}
