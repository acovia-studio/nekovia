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
	"sync"
)

const maxHostnameLength = 255

// Backend describes the configured game server behind a tunnel.
type Backend struct {
	Name    string
	Addr    string
	Motd    json.RawMessage
	Favicon string
}

// Tunnel owns one public listener and the sessions accepted through it.
type Tunnel struct {
	proxy      *Proxy
	backend    Backend
	listenIP   string
	listenPort int
	listener   net.Listener

	sessionsMu sync.RWMutex
	Sessions   []*Session
}

func (proxy *Proxy) buildTunnel(config serverConfig) (*Tunnel, error) {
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

	return &Tunnel{
		proxy: proxy,
		backend: Backend{
			Name:    name,
			Addr:    net.JoinHostPort(host, strconv.Itoa(port)),
			Motd:    motd,
			Favicon: favicon,
		},
		listenIP:   ip,
		listenPort: config.Port,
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

	proxy.logger.Printf("listening on %s -> %s", tunnel.listener.Addr(), tunnel.backend.Name)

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

func (tunnel *Tunnel) listen() error {
	address := net.JoinHostPort(tunnel.listenIP, strconv.Itoa(tunnel.listenPort))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}

	tunnel.listener = listener

	return nil
}

func (tunnel *Tunnel) newSession(connection net.Conn, reader *bufio.Reader) *Session {
	return &Session{
		proxy:   tunnel.proxy,
		Backend: tunnel.backend,
		conn:    connection,
		reader:  reader,
	}
}

func (tunnel *Tunnel) addSession(session *Session) {
	tunnel.sessionsMu.Lock()
	tunnel.Sessions = append(tunnel.Sessions, session)
	tunnel.sessionsMu.Unlock()
}

func (tunnel *Tunnel) removeSession(session *Session) {
	tunnel.sessionsMu.Lock()
	defer tunnel.sessionsMu.Unlock()

	for index, current := range tunnel.Sessions {
		if current == session {
			tunnel.Sessions = append(tunnel.Sessions[:index], tunnel.Sessions[index+1:]...)
			return
		}
	}
}

func (tunnel *Tunnel) sessionSnapshot() []*Session {
	tunnel.sessionsMu.RLock()
	defer tunnel.sessionsMu.RUnlock()

	sessions := make([]*Session, len(tunnel.Sessions))
	copy(sessions, tunnel.Sessions)

	return sessions
}

func (tunnel *Tunnel) serve() error {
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

func (tunnel *Tunnel) serveConnection(connection net.Conn) {
	session := tunnel.newSession(connection, bufio.NewReader(connection))
	tunnel.addSession(session)

	defer func() {
		tunnel.removeSession(session)
		_ = connection.Close()
	}()

	session.serve()
}

func (tunnel *Tunnel) close() {
	if tunnel.listener != nil {
		_ = tunnel.listener.Close()
	}

	for _, session := range tunnel.sessionSnapshot() {
		session.close()
	}
}
