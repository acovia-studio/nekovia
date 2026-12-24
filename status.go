package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"sync"
	"time"
)

const (
	defaultDescription = "Nekovia Reverse Proxy Server"

	backendStatusProtocol int32 = 0
)

func versionNumber(name string) string {
	for i := 0; i < len(name); i++ {
		if length := snapshotVersionAt(name, i); length > 0 {
			return name[i : i+length]
		}

		if length := dottedVersionAt(name, i); length > 0 {
			return name[i : i+length]
		}
	}

	return ""
}

func snapshotVersionAt(name string, start int) int {
	if start+6 > len(name) {
		return 0
	}

	if !isASCIIDigit(name[start]) || !isASCIIDigit(name[start+1]) || name[start+2] != 'w' ||
		!isASCIIDigit(name[start+3]) || !isASCIIDigit(name[start+4]) ||
		name[start+5] < 'a' || name[start+5] > 'z' {
		return 0
	}

	return 6
}

func dottedVersionAt(name string, start int) int {
	if start >= len(name) || !isASCIIDigit(name[start]) {
		return 0
	}

	end := start
	for end < len(name) && isASCIIDigit(name[end]) {
		end++
	}

	dots := 0
	for end+1 < len(name) && name[end] == '.' && isASCIIDigit(name[end+1]) {
		dots++
		end++
		for end < len(name) && isASCIIDigit(name[end]) {
			end++
		}
	}

	if dots == 0 {
		return 0
	}

	if end < len(name) && (name[end] == '-' || name[end] == '+') {
		suffixEnd := end + 1
		for suffixEnd < len(name) && isVersionSuffixByte(name[suffixEnd]) {
			suffixEnd++
		}

		if suffixEnd > end+1 {
			end = suffixEnd
		}
	}

	return end - start
}

func isASCIIDigit(value byte) bool {
	return value >= '0' && value <= '9'
}

func isVersionSuffixByte(value byte) bool {
	return isASCIIDigit(value) ||
		value >= 'A' && value <= 'Z' ||
		value >= 'a' && value <= 'z' ||
		value == '.' || value == '_' || value == '+' || value == '-'
}

type Player struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

type serverStatus struct {
	Online bool
	statusResponse
}

type statusResponse struct {
	Version     statusVersion   `json:"version"`
	Players     statusPlayers   `json:"players"`
	Description json.RawMessage `json:"description"`
	Favicon     string          `json:"favicon,omitempty"`
}

type statusVersion struct {
	Name     string `json:"name"`
	Protocol int    `json:"protocol"`
}

type statusPlayers struct {
	Max    int      `json:"max"`
	Online int      `json:"online"`
	Sample []Player `json:"sample"`
}

func buildStatusRequest(host string, port uint16) []byte {
	var handshake bytes.Buffer
	_ = writeVarInt(&handshake, 0)
	_ = writeVarInt(&handshake, backendStatusProtocol)
	_ = writeString(&handshake, host, maxHostnameLength)
	handshake.Write([]byte{byte(port >> 8), byte(port)})
	_ = writeVarInt(&handshake, stateStatus)

	var request bytes.Buffer
	request.Grow(handshake.Len() + 8)
	_ = writePacket(&request, handshake.Bytes())
	_ = writePacket(&request, []byte{0})

	return request.Bytes()
}

// queryStatus asks one backend for its status.
func (tunnel *tunnel) queryStatus(ctx context.Context) (serverStatus, error) {
	var dialer net.Dialer

	connection, err := dialer.DialContext(ctx, "tcp", tunnel.addr)
	if err != nil {
		return serverStatus{}, err
	}
	defer connection.Close()

	reader := bufio.NewReader(connection)

	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(statusTimeout)
	}

	if err := connection.SetDeadline(deadline); err != nil {
		return serverStatus{}, err
	}

	if err := writeAll(connection, tunnel.statusRequest); err != nil {
		return serverStatus{}, err
	}

	packet, err := readPacket(reader)
	if err != nil {
		return serverStatus{}, err
	}

	status, err := parseStatusResponse(packet)
	if err != nil {
		return serverStatus{}, err
	}

	return serverStatus{Online: true, statusResponse: status}, nil
}

func parseStatusResponse(packet []byte) (statusResponse, error) {
	reader := bytes.NewReader(packet)

	packetID, err := readVarInt(reader)
	if err != nil {
		return statusResponse{}, err
	}

	if packetID != 0 {
		return statusResponse{}, fmt.Errorf("minecraft: unexpected status packet %d", packetID)
	}

	value, err := readBytesString(reader, maxStringSize)
	if err != nil {
		return statusResponse{}, err
	}

	var status statusResponse
	if err := json.Unmarshal(value, &status); err != nil {
		return statusResponse{}, fmt.Errorf("minecraft: parse status json: %w", err)
	}

	status.Version.Name = versionNumber(status.Version.Name)

	return status, nil
}

type statusCacheKey struct {
	server string
	api    bool
}

type cachedStatusPacket struct {
	data      []byte
	expiresAt time.Time
}

type statusBuild struct {
	done chan struct{}
	data []byte
	err  error
}

type statusCache struct {
	mutex     sync.RWMutex
	packets   map[statusCacheKey]cachedStatusPacket
	buildings map[statusCacheKey]*statusBuild
	inflight  map[string]*statusFetch
}

type statusFetch struct {
	done   chan struct{}
	status serverStatus
}

func (cache *statusCache) get(key statusCacheKey) ([]byte, bool) {
	cache.mutex.RLock()
	packet, ok := cache.packets[key]
	cache.mutex.RUnlock()

	if !ok || !time.Now().Before(packet.expiresAt) {
		return nil, false
	}

	return packet.data, true
}

func (cache *statusCache) claim(key statusCacheKey) ([]byte, *statusBuild, bool) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	if packet, ok := cache.packets[key]; ok {
		if time.Now().Before(packet.expiresAt) {
			return packet.data, nil, false
		}

		delete(cache.packets, key)
	}

	if build, ok := cache.buildings[key]; ok {
		return nil, build, false
	}

	if cache.buildings == nil {
		cache.buildings = make(map[statusCacheKey]*statusBuild)
	}

	build := &statusBuild{done: make(chan struct{})}
	cache.buildings[key] = build

	return nil, build, true
}

func (cache *statusCache) put(key statusCacheKey, data []byte) {
	now := time.Now()

	cache.mutex.Lock()
	defer cache.mutex.Unlock()

	if cache.packets == nil {
		cache.packets = make(map[statusCacheKey]cachedStatusPacket)
	}

	if _, ok := cache.packets[key]; !ok && len(cache.packets) >= maxCachedStatusPackets {
		for cachedKey, packet := range cache.packets {
			if !now.Before(packet.expiresAt) {
				delete(cache.packets, cachedKey)
			}
		}

		if len(cache.packets) >= maxCachedStatusPackets {
			return
		}
	}

	cache.packets[key] = cachedStatusPacket{
		data:      data,
		expiresAt: now.Add(statusCacheTTL),
	}
}

func (cache *statusCache) finish(key statusCacheKey, build *statusBuild, data []byte, err error) {
	build.data = data
	build.err = err

	cache.mutex.Lock()
	delete(cache.buildings, key)
	close(build.done)
	cache.mutex.Unlock()
}

func (cache *statusCache) fetch(ctx context.Context, server *tunnel) serverStatus {
	cache.mutex.Lock()
	if inflight := cache.inflight[server.name]; inflight != nil {
		cache.mutex.Unlock()

		select {
		case <-inflight.done:
			return inflight.status
		case <-ctx.Done():
			return serverStatus{}
		}
	}

	if cache.inflight == nil {
		cache.inflight = make(map[string]*statusFetch)
	}

	inflight := &statusFetch{done: make(chan struct{})}
	cache.inflight[server.name] = inflight
	cache.mutex.Unlock()

	status, _ := server.queryStatus(ctx)
	inflight.status = status

	cache.mutex.Lock()
	delete(cache.inflight, server.name)
	close(inflight.done)
	cache.mutex.Unlock()

	return inflight.status
}

func (cache *statusCache) fetchAll(ctx context.Context, servers map[string]*tunnel) map[string]serverStatus {
	results := make(map[string]serverStatus, len(servers))

	var (
		waitGroup sync.WaitGroup
		mutex     sync.Mutex
	)

	for name, server := range servers {
		waitGroup.Add(1)

		go func(name string, server *tunnel) {
			defer waitGroup.Done()

			status := cache.fetch(ctx, server)

			mutex.Lock()
			results[name] = status
			mutex.Unlock()
		}(name, server)
	}

	waitGroup.Wait()

	return results
}

// fetchStatus asks every configured backend for its current status.
func (proxy *Proxy) fetchStatus(ctx context.Context) map[string]serverStatus {
	return proxy.statuses.fetchAll(ctx, proxy.tunnelSnapshot())
}

func (proxy *Proxy) cachedStatus(key statusCacheKey) ([]byte, bool) {
	return proxy.statuses.get(key)
}

func (proxy *Proxy) loadStatus(ctx context.Context, key statusCacheKey, build func(map[string]serverStatus) ([]byte, error)) ([]byte, error) {
	data, pending, leader := proxy.statuses.claim(key)
	if data != nil {
		return data, nil
	}

	if !leader {
		select {
		case <-pending.done:
			return pending.data, pending.err
		case <-ctx.Done():
			return build(offlineStatuses(proxy.tunnelSnapshot()))
		}
	}

	statuses := proxy.fetchStatus(ctx)
	data, err := build(statuses)
	if err == nil && ctx.Err() == nil {
		proxy.statuses.put(key, data)
	}

	proxy.statuses.finish(key, pending, data, err)

	return data, err
}

func (proxy *Proxy) tunnelStatusResponse(ctx context.Context, tunnel *tunnel) ([]byte, error) {
	key := statusCacheKey{server: tunnel.name}

	if data, ok := proxy.cachedStatus(key); ok {
		return data, nil
	}

	return proxy.loadStatus(ctx, key, tunnel.buildStatusPacket)
}

func (tunnel *tunnel) buildStatusPacket(servers map[string]serverStatus) ([]byte, error) {
	data, err := marshalStatusResponse(tunnel.buildStatus(servers))
	if err != nil {
		return nil, err
	}

	return buildStringPacket(0, data, maxStringSize)
}

func offlineStatuses(servers map[string]*tunnel) map[string]serverStatus {
	results := make(map[string]serverStatus, len(servers))

	for name := range servers {
		results[name] = serverStatus{}
	}

	return results
}

func (tunnel *tunnel) maxCount(status serverStatus) int {
	if tunnel.maxPlayers > 0 {
		return tunnel.maxPlayers
	}
	if status.Online {
		return status.Players.Max
	}
	return 0
}

// aggregateStatus aggregates the online player count and sample across reachable backends.
func (tunnel *tunnel) aggregateStatus(servers map[string]serverStatus) (int, []Player) {
	online := 0
	players := []Player{}

	for serverName, serverStatus := range servers {
		if !serverStatus.Online {
			continue
		}

		online += serverStatus.Players.Online

		for _, player := range serverStatus.Players.Sample {
			if tunnel.pingPlayerPrefix {
				player.Name = serverName + "::" + player.Name
			}

			players = append(players, player)
		}
	}

	sortPlayers(players)

	return online, players
}

func (tunnel *tunnel) buildStatus(servers map[string]serverStatus) statusResponse {
	selected := servers[tunnel.name]
	online, sample := tunnel.aggregateStatus(servers)

	versionName := "Nekovia"
	if selected.Version.Name != "" {
		versionName += " " + selected.Version.Name
	}

	description := json.RawMessage(nil)
	switch {
	case len(tunnel.motd) > 0:
		description = tunnel.motd
	case selected.Online && hasJSONValue(selected.Description):
		description = selected.Description
	case selected.Online:
		description = textComponent(defaultDescription)
	default:
		description = textComponent(tunnel.statusUnavailable)
	}

	favicon := tunnel.favicon
	if favicon == "" && selected.Online {
		favicon = selected.Favicon
	}

	maxPlayers := tunnel.maxPlayers
	if maxPlayers <= 0 && selected.Online {
		maxPlayers = selected.Players.Max
	}

	return statusResponse{
		Version: statusVersion{
			Name:     versionName,
			Protocol: selected.Version.Protocol,
		},
		Players: statusPlayers{
			Max:    maxPlayers,
			Online: online,
			Sample: sample,
		},
		Description: description,
		Favicon:     favicon,
	}
}

func hasJSONValue(value json.RawMessage) bool {
	return len(value) > 0 && !bytes.Equal(value, []byte("null"))
}

func marshalStatusResponse(response statusResponse) ([]byte, error) {
	data, err := json.Marshal(response)
	if err != nil {
		return nil, err
	}

	if len(data) <= maxStringSize {
		return data, nil
	}

	response.Favicon = ""

	data, err = json.Marshal(response)
	if err != nil {
		return nil, err
	}

	if len(data) <= maxStringSize {
		return data, nil
	}

	sample := response.Players.Sample
	low, high := 0, len(sample)

	for low < high {
		middle := (low + high + 1) / 2
		response.Players.Sample = sample[:middle]

		data, err = json.Marshal(response)
		if err != nil {
			return nil, err
		}

		if len(data) <= maxStringSize {
			low = middle
		} else {
			high = middle - 1
		}
	}

	response.Players.Sample = sample[:low]

	return json.Marshal(response)
}

func textComponent(text string) json.RawMessage {
	data, _ := json.Marshal(struct {
		Text string `json:"text"`
	}{Text: text})

	return data
}

func nonNilPlayers(players []Player) []Player {
	if players == nil {
		return []Player{}
	}

	return players
}

func sortPlayers(players []Player) {
	slices.SortFunc(players, func(a, b Player) int {
		return cmp.Or(
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.ID, b.ID),
		)
	})
}
