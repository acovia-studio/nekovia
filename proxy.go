package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	handshakeTimeout       = 10 * time.Second
	statusRequestTimeout   = 10 * time.Second
	pingTimeout            = 30 * time.Second
	loginTimeout           = 5 * time.Second
	statusCacheTTL         = time.Second
	maxCachedStatusPackets = 64
	disconnectWriteTimeout = 5 * time.Second
	shutdownTimeout        = 5 * time.Second
	httpReadHeaderTimeout  = 5 * time.Second
	httpIdleTimeout        = 60 * time.Second
)

type Proxy struct {
	config   Config
	logger   *log.Logger
	Router   *Router
	statuses statusCache

	tunnelsMu sync.RWMutex
	Tunnels   []*Tunnel
	closed    bool
}

// newProxy assumes a normalized, structurally valid config.
func newProxy(config Config) *Proxy {
	return &Proxy{
		config: config,
		logger: log.Default(),
		Router: newRouter(config.MaxPlayers),
	}
}

func (proxy *Proxy) addTunnel(tunnel *Tunnel) bool {
	proxy.tunnelsMu.Lock()
	defer proxy.tunnelsMu.Unlock()

	if proxy.closed {
		return false
	}

	proxy.Tunnels = append(proxy.Tunnels, tunnel)

	return true
}

func (proxy *Proxy) tunnel(name string) *Tunnel {
	proxy.tunnelsMu.RLock()
	defer proxy.tunnelsMu.RUnlock()

	for _, tunnel := range proxy.Tunnels {
		if tunnel.backend.Name == name {
			return tunnel
		}
	}

	return nil
}

func (proxy *Proxy) tunnelSnapshot() []*Tunnel {
	proxy.tunnelsMu.RLock()
	defer proxy.tunnelsMu.RUnlock()

	tunnels := make([]*Tunnel, len(proxy.Tunnels))
	copy(tunnels, proxy.Tunnels)

	return tunnels
}

func (proxy *Proxy) closeTunnels() {
	proxy.tunnelsMu.Lock()
	proxy.closed = true
	tunnels := make([]*Tunnel, len(proxy.Tunnels))
	copy(tunnels, proxy.Tunnels)
	proxy.tunnelsMu.Unlock()

	for _, tunnel := range tunnels {
		tunnel.close()
	}
}

func (proxy *Proxy) serveHTTP(failures chan<- error) (func(bool) error, error) {
	address := net.JoinHostPort(proxy.config.HTTP.Address, strconv.Itoa(proxy.config.HTTP.Port))

	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen on http %s: %w", address, err)
	}

	proxy.logger.Printf("http listening on %s", listener.Addr())

	server := &http.Server{
		Handler:           proxy.httpHandler(),
		ReadHeaderTimeout: httpReadHeaderTimeout,
		IdleTimeout:       httpIdleTimeout,
	}

	go func() {
		failures <- server.Serve(listener)
	}()

	return func(force bool) error {
		defer listener.Close()

		if force {
			return server.Close()
		}

		ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()

		return server.Shutdown(ctx)
	}, nil
}

func (proxy *Proxy) run(ctx context.Context) error {
	failures := make(chan error, len(proxy.config.Servers)+1)
	defer proxy.closeTunnels()

	for _, server := range proxy.config.Servers {
		go func(serverConfig serverConfig) {
			if err := proxy.newTunnel(serverConfig); err != nil {
				failures <- err
			}
		}(server)
	}

	var stopHTTP func(bool) error
	if proxy.config.HTTP.Enable {
		var err error
		stopHTTP, err = proxy.serveHTTP(failures)
		if err != nil {
			return err
		}
	}

	for {
		select {
		case err := <-failures:
			if stopHTTP != nil {
				_ = stopHTTP(true)
			}
			return err
		case <-ctx.Done():
			proxy.closeTunnels()

			if stopHTTP != nil {
				return stopHTTP(false)
			}

			return nil
		}
	}
}
