package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	loginTimeout  = 5 * time.Second
	statusTimeout = 5 * time.Second
)

type target struct {
	name    string
	address string
	host    string
	port    uint16
}

func normalizeDomain(address string) string {
	if index := strings.IndexByte(address, 0); index >= 0 {
		address = address[:index]
	}

	address = strings.TrimSpace(address)

	if host, _, err := net.SplitHostPort(address); err == nil {
		address = host
	}

	address = strings.TrimSuffix(address, ".")

	return strings.ToLower(address)
}

func parseTarget(name, address string) (target, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return target{}, fmt.Errorf("server %q has no address", name)
	}

	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		host, portText = address, strconv.Itoa(defaultServerPort)
	}

	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")

	if host == "" {
		return target{}, fmt.Errorf("server %q has no host", name)
	}

	if len(host) > 255 {
		return target{}, fmt.Errorf("server %q has a host name that is too long", name)
	}

	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return target{}, fmt.Errorf("server %q has an invalid port %q", name, portText)
	}

	return target{
		name:    name,
		address: net.JoinHostPort(host, strconv.Itoa(port)),
		host:    host,
		port:    uint16(port),
	}, nil
}

type Proxy struct {
	config  Config
	login   target
	servers map[string]target
	domains map[string]target
	logger  *log.Logger
}

func newProxy(config Config) (*Proxy, error) {
	config.normalize()

	if err := config.validate(); err != nil {
		return nil, err
	}

	servers := make(map[string]target, len(config.Servers))
	domains := make(map[string]target, len(config.Domains))

	var login target

	for name, address := range config.Servers {
		server, err := parseTarget(name, address)
		if err != nil {
			return nil, err
		}

		if name == config.Login {
			login = server
		}

		servers[name] = server
	}

	for domain, name := range config.Domains {
		domains[normalizeDomain(domain)] = servers[name]
	}

	return &Proxy{
		config:  config,
		login:   login,
		servers: servers,
		domains: domains,
		logger:  log.Default(),
	}, nil
}

func (proxy *Proxy) Serve(listener net.Listener) error {
	for {
		connection, err := listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}

			return err
		}

		proxy.logger.Println("get connect from:", connection.RemoteAddr().String())
		go proxy.serveConnection(connection)
	}
}

func (proxy *Proxy) serveConnection(connection net.Conn) {
	defer connection.Close()

	reader := bufio.NewReader(connection)

	if err := connection.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}

	payload, err := readPacket(reader)
	if err != nil {
		return
	}

	handshake, err := parseHandshake(payload)
	if err != nil {
		return
	}

	if err := connection.SetReadDeadline(time.Time{}); err != nil {
		return
	}

	target := proxy.route(handshake.Address)

	switch handshake.NextState {
	case 1:
		proxy.handleStatus(connection, reader, handshake.Protocol, target)
	case 2, 3:
		proxy.handleLogin(connection, reader, payload, target)
	}
}

func (proxy *Proxy) handleStatus(connection net.Conn, reader *bufio.Reader, protocol int32, server target) {
	if err := connection.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return
	}

	request, err := readPacket(reader)
	if err != nil {
		return
	}

	requestReader := bytes.NewReader(request)

	packetID, err := readVarInt(requestReader)
	if err != nil || packetID != 0 {
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), statusTimeout)
	defer cancel()

	status, _ := queryStatus(ctx, server, protocol)
	status.Name = server.name

	response := proxy.buildStatus(map[string]backendStatus{server.name: status}, server.name, protocol)

	data, err := marshalStatusResponse(response)
	if err != nil {
		return
	}

	var payload bytes.Buffer
	_ = writeVarInt(&payload, 0)

	if err := writeString(&payload, string(data), maxStringSize); err != nil {
		proxy.logger.Printf("status response is too large: %v", err)
		return
	}

	if err := writePacket(connection, payload.Bytes()); err != nil {
		return
	}

	if err := connection.SetReadDeadline(time.Now().Add(30 * time.Second)); err != nil {
		return
	}

	for {
		packet, err := readPacket(reader)
		if err != nil {
			return
		}

		packetReader := bytes.NewReader(packet)

		packetID, err := readVarInt(packetReader)
		if err != nil || packetID != 1 {
			return
		}

		var value int64
		if err := binary.Read(packetReader, binary.BigEndian, &value); err != nil {
			return
		}

		var pong bytes.Buffer
		_ = writeVarInt(&pong, 1)
		if err := binary.Write(&pong, binary.BigEndian, value); err != nil {
			return
		}

		if err := writePacket(connection, pong.Bytes()); err != nil {
			return
		}
	}
}

func (proxy *Proxy) route(address string) target {
	if server, ok := proxy.domains[normalizeDomain(address)]; ok {
		return server
	}

	return proxy.login
}

func (proxy *Proxy) handleLogin(connection net.Conn, reader *bufio.Reader, handshake []byte, server target) {
	dialer := net.Dialer{Timeout: loginTimeout}

	backend, err := dialer.Dial("tcp", server.address)
	if err != nil {
		proxy.logger.Printf("connect to server %s: %v", server.name, err)
		proxy.rejectLogin(connection, reader, proxy.config.Messages.LoginUnreachable)
		return
	}
	defer backend.Close()

	if err := writePacket(backend, handshake); err != nil {
		proxy.logger.Printf("send handshake to server %s: %v", server.name, err)
		proxy.rejectLogin(connection, reader, proxy.config.Messages.LoginUnreachable)
		return
	}

	done := make(chan struct{})

	go func() {
		defer close(done)

		io.Copy(backend, reader)
		backend.Close()
	}()

	io.Copy(connection, backend)
	connection.Close()

	<-done
}

func (proxy *Proxy) rejectLogin(connection net.Conn, reader *bufio.Reader, message string) {
	if err := connection.SetReadDeadline(time.Now().Add(2 * time.Second)); err == nil {
		_, _ = readPacket(reader)
	}

	proxy.sendLoginDisconnect(connection, message)

	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err == nil {
		_, _ = io.Copy(io.Discard, reader)
	}
}

func (proxy *Proxy) sendLoginDisconnect(connection net.Conn, message string) {
	if message == "" {
		return
	}

	if err := connection.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return
	}

	var payload bytes.Buffer
	_ = writeVarInt(&payload, 0)

	if err := writeString(&payload, string(textComponent(message)), maxStringSize); err != nil {
		return
	}

	_ = writePacket(connection, payload.Bytes())
}

func (proxy *Proxy) run(ctx context.Context) error {
	address := net.JoinHostPort(proxy.config.Address, strconv.Itoa(proxy.config.Port))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", address, err)
	}
	defer listener.Close()

	var httpListener net.Listener

	if proxy.config.HTTP.Enable {
		httpAddress := net.JoinHostPort(proxy.config.HTTP.Address, strconv.Itoa(proxy.config.HTTP.Port))

		httpListener, err = net.Listen("tcp", httpAddress)
		if err != nil {
			return fmt.Errorf("listen on http %s: %w", httpAddress, err)
		}
		defer httpListener.Close()
	}

	proxy.logger.Printf("login server: %s (%s)", proxy.login.name, proxy.login.address)
	proxy.logger.Printf("listening on %s", listener.Addr())

	if httpListener != nil {
		proxy.logger.Printf("http listening on %s", httpListener.Addr())
	}

	failures := make(chan error, 2)

	go func() {
		failures <- proxy.Serve(listener)
	}()

	var httpServer *http.Server

	if httpListener != nil {
		httpServer = &http.Server{
			Handler:           proxy.httpHandler(),
			ReadHeaderTimeout: 5 * time.Second,
			IdleTimeout:       60 * time.Second,
		}

		go func() {
			failures <- httpServer.Serve(httpListener)
		}()
	}

	select {
	case err := <-failures:
		if httpServer != nil {
			httpServer.Close()
		}

		return err
	case <-ctx.Done():
	}

	listener.Close()

	if httpServer != nil {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return err
		}
	}

	return nil
}
