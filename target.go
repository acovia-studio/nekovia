package main

import (
	"fmt"
	"net"
	"strconv"
	"strings"
)

const maxHostnameLength = 255

type target struct {
	name          string
	address       string // host:port used for dialing
	host          string // host used in the status handshake
	port          uint16
	statusRequest []byte // prebuilt handshake + status request frames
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

	if len(host) > maxHostnameLength {
		return target{}, fmt.Errorf("server %q has a host name that is too long", name)
	}

	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return target{}, fmt.Errorf("server %q has an invalid port %q", name, portText)
	}

	return target{
		name:          name,
		address:       net.JoinHostPort(host, strconv.Itoa(port)),
		host:          host,
		port:          uint16(port),
		statusRequest: buildStatusRequest(host, uint16(port)),
	}, nil
}
