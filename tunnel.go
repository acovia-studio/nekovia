package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
)

const maxHostnameLength = 255

type tunnel struct {
	listener      net.Listener
	config        serverConfig
	statusRequest []byte // prebuilt handshake + status request frames
	logger        *log.Logger
	status        statusProvider
	limiter       playerLimiter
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

	config.IP = ip
	config.Addr = net.JoinHostPort(host, strconv.Itoa(port))
	config.Motd = motd
	config.Favicon = favicon
	config.maxPlayers = proxy.config.MaxPlayers
	config.proxyFull = proxy.config.Messages.ProxyFull
	config.pingPlayerPrefix = proxy.config.PingPlayerPrefix
	config.statusUnavailable = proxy.config.Messages.StatusUnavailable
	config.loginUnreachable = proxy.config.Messages.LoginUnreachable

	return &tunnel{
		config:        config,
		statusRequest: buildStatusRequest(host, uint16(port)),
		logger:        proxy.logger,
		status:        proxy,
		limiter:       proxy,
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

	proxy.logger.Printf("listening on %s -> %s", tunnel.listener.Addr(), tunnel.config.Name)

	return tunnel.serve()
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
	address := net.JoinHostPort(tunnel.config.IP, strconv.Itoa(tunnel.config.Port))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	tunnel.listener = listener

	return nil
}

func (tunnel *tunnel) newSession(connection net.Conn, reader *bufio.Reader) *session {
	return &session{
		logger:  tunnel.logger,
		status:  tunnel.status,
		limiter: tunnel.limiter,
		config:  tunnel.config,
		conn:    connection,
		reader:  reader,
	}
}

func (tunnel *tunnel) serve() error {
	for {
		connection, err := tunnel.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}

			return err
		}

		go tunnel.serveConnection(connection)
	}
}

func (tunnel *tunnel) serveConnection(connection net.Conn) {
	s := tunnel.newSession(connection, bufio.NewReader(connection))
	defer connection.Close()

	if err := s.readHandshake(); err != nil {
		return
	}

	switch s.handshake.NextState {
	case stateStatus:
		s.handleStatus()
	case stateLogin, stateTransfer:
		s.handleLogin()
	}
}

func (tunnel *tunnel) close() {
	if tunnel.listener != nil {
		tunnel.listener.Close()
	}
}
