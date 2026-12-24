package main

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
)

const maxHostnameLength = 255

type tunnel struct {
	proxy         *Proxy
	listener      net.Listener
	name          string
	port          int
	address       string // host:port used for dialing
	statusRequest []byte // prebuilt handshake + status request frames
	motd          json.RawMessage
	maxPlayers    int
	favicon       string
}

func (proxy *Proxy) buildTunnel(config serverConfig) (*tunnel, error) {
	name := config.Name
	address := strings.TrimSpace(config.Address)
	if address == "" {
		return nil, fmt.Errorf("server %q has no address", name)
	}

	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		host, portText = address, strconv.Itoa(defaultServerPort)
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

	return &tunnel{
		proxy:         proxy,
		name:          name,
		port:          config.Port,
		address:       net.JoinHostPort(host, strconv.Itoa(port)),
		statusRequest: buildStatusRequest(host, uint16(port)),
		motd:          motd,
		maxPlayers:    config.MaxPlayers,
		favicon:       favicon,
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
	address := net.JoinHostPort("", strconv.Itoa(tunnel.port))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	tunnel.listener = listener

	return nil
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
	s := &session{
		tunnel: tunnel,
		conn:   connection,
		reader: bufio.NewReader(connection),
	}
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
