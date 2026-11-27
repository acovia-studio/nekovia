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
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	loginTimeout     = 5 * time.Second
	statusTimeout    = 5 * time.Second
	srvLookupTimeout = 3 * time.Second
)

type target struct {
	name    string
	address string
	host    string
	port    uint16
	hasPort bool
}

func parseTarget(name, address string) (target, error) {
	address = strings.TrimSpace(address)
	if address == "" {
		return target{}, fmt.Errorf("server %q has no address", name)
	}

	host, portText, err := net.SplitHostPort(address)
	hasPort := err == nil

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
		hasPort: hasPort,
	}, nil
}

var lookupSRV = func(ctx context.Context, host string) ([]*net.SRV, error) {
	_, records, err := net.DefaultResolver.LookupSRV(ctx, "minecraft", "tcp", host)

	return records, err
}

func pickSRV(records []*net.SRV) *net.SRV {
	var best *net.SRV

	for _, record := range records {
		if record == nil {
			continue
		}

		if best == nil || record.Priority < best.Priority || (record.Priority == best.Priority && record.Weight > best.Weight) {
			best = record
		}
	}

	return best
}

func resolveTarget(server target) target {
	if server.hasPort || strings.Contains(server.host, ":") || net.ParseIP(server.host) != nil {
		return server
	}

	ctx, cancel := context.WithTimeout(context.Background(), srvLookupTimeout)
	defer cancel()

	records, err := lookupSRV(ctx, server.host)
	if err != nil {
		return server
	}

	record := pickSRV(records)
	if record == nil {
		return server
	}

	host := strings.TrimSuffix(record.Target, ".")
	if host == "" || record.Port == 0 {
		return server
	}

	// SRV redirects the TCP connection; the handshake keeps the original host.
	server.address = net.JoinHostPort(host, strconv.Itoa(int(record.Port)))
	server.port = record.Port

	return server
}

type Proxy struct {
	config  Config
	login   target
	servers []target
	logger  *log.Logger
}

func newProxy(config Config) (*Proxy, error) {
	config.normalize()

	if err := config.validate(); err != nil {
		return nil, err
	}

	names := make([]string, 0, len(config.Servers))
	for name := range config.Servers {
		names = append(names, name)
	}
	sort.Strings(names)

	servers := make([]target, 0, len(names))

	var login target

	for _, name := range names {
		server, err := parseTarget(name, config.Servers[name])
		if err != nil {
			return nil, err
		}

		server = resolveTarget(server)

		if name == config.Login {
			login = server
		}

		servers = append(servers, server)
	}

	return &Proxy{
		config:  config,
		login:   login,
		servers: servers,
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

	switch handshake.NextState {
	case 1:
		proxy.handleStatus(connection, reader, handshake)
	case 2, 3:
		proxy.handleLogin(connection, reader, payload)
	}
}

func (proxy *Proxy) handleStatus(connection net.Conn, reader *bufio.Reader, handshake Handshake) {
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

	servers := proxy.queryStatuses(ctx, handshake.Protocol, true) // measure the login round trip
	response := proxy.buildStatus(servers, handshake.Protocol)
	latency := proxy.loginLatency(servers)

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

		// Make the client's measured latency include the login server's round trip.
		if latency > 0 {
			time.Sleep(latency)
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

func (proxy *Proxy) handleLogin(connection net.Conn, reader *bufio.Reader, handshake []byte) {
	dialer := net.Dialer{Timeout: loginTimeout}

	backend, err := dialer.Dial("tcp", proxy.login.address)
	if err != nil {
		proxy.logger.Printf("connect to login server %s: %v", proxy.login.name, err)
		proxy.rejectLogin(connection, reader, proxy.config.Messages.LoginUnreachable)
		return
	}
	defer backend.Close()

	if err := writePacket(backend, handshake); err != nil {
		proxy.logger.Printf("send handshake to login server %s: %v", proxy.login.name, err)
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
	// Consume Login Start first: closing with unread data can turn the
	// disconnect write into a TCP reset, which the client may never display.
	if err := connection.SetReadDeadline(time.Now().Add(2 * time.Second)); err == nil {
		_, _ = readPacket(reader)
	}

	proxy.sendLoginDisconnect(connection, message)

	// Give the client a moment to read the disconnect and close.
	if err := connection.SetReadDeadline(time.Now().Add(time.Second)); err == nil {
		_, _ = io.Copy(io.Discard, reader)
	}
}

// sendLoginDisconnect sends the clientbound Login Disconnect packet (0x00).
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
