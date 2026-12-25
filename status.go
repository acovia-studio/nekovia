package main

import (
	"cmp"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

const zeroUUID = "00000000-0000-0000-0000-000000000000"

type Player struct {
	Name string `json:"name"`
	ID   string `json:"id,omitempty"`
}

func newPlayer(name string) Player {
	return Player{Name: name, ID: zeroUUID}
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

type statusCacheKey struct {
	server   string
	protocol int32
	api      bool
}

type cachedStatusPacket struct {
	data      []byte
	expiresAt time.Time
}

type statusCache struct {
	mutex   sync.RWMutex
	packets map[statusCacheKey]cachedStatusPacket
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

func (cache *statusCache) getOrBuild(key statusCacheKey, build func() ([]byte, error)) ([]byte, error) {
	if data, ok := cache.get(key); ok {
		return data, nil
	}

	data, err := build()
	if err != nil {
		return nil, err
	}

	cache.put(key, data)

	return data, nil
}

func (s *Session) buildStatusPacket() ([]byte, error) {
	data, err := marshalStatusResponse(s.buildStatus())
	if err != nil {
		return nil, err
	}

	return buildStringPacket(0, data, maxStringSize)
}

func (s *Session) buildStatus() statusResponse {
	sessions := s.proxy.Router.snapshot()
	prefix := s.proxy.config.PingPlayerPrefix

	players := make([]Player, 0, len(sessions))
	for _, session := range sessions {
		name := session.PlayerName
		if prefix {
			name = session.Backend.Name + "::" + name
		}

		players = append(players, newPlayer(name))
	}

	sortPlayers(players)

	description := s.Backend.Motd
	if len(description) == 0 {
		description = textComponent(s.proxy.config.Messages.StatusUnavailable)
	}

	return statusResponse{
		Version: statusVersion{
			Name:     "Nekovia",
			Protocol: int(s.handshake.Protocol),
		},
		Players: statusPlayers{
			Max:    s.proxy.config.MaxPlayers,
			Online: len(sessions),
			Sample: players,
		},
		Description: description,
		Favicon:     s.Backend.Favicon,
	}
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

func sortPlayers(players []Player) {
	slices.SortFunc(players, func(a, b Player) int {
		return cmp.Or(
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.ID, b.ID),
		)
	})
}
