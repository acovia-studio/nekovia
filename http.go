package main

import (
	"context"
	"encoding/json"
	"net/http"
)

type apiStatusResponse struct {
	Online  int                  `json:"online"`
	Max     int                  `json:"max"`
	Players []Player             `json:"players"`
	Servers map[string]apiServer `json:"servers"`
}

type apiServer struct {
	Online      bool     `json:"online"`
	Error       string   `json:"error,omitempty"`
	Version     string   `json:"version,omitempty"`
	Protocol    int      `json:"protocol,omitempty"`
	OnlineCount int      `json:"online_count"`
	MaxCount    int      `json:"max_count"`
	Players     []Player `json:"players"`
}

func (proxy *Proxy) httpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/status", proxy.handleStatusAPI)

	return mux
}

func (proxy *Proxy) handleStatusAPI(writer http.ResponseWriter, request *http.Request) {
	ctx, cancel := context.WithTimeout(request.Context(), statusTimeout)
	defer cancel()

	body, err := proxy.apiStatusResponse(ctx)

	writer.Header().Set("Content-Type", "application/json; charset=utf-8")
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Access-Control-Allow-Origin", "*")

	if err != nil {
		proxy.logger.Printf("write http status: %v", err)
		writer.WriteHeader(http.StatusInternalServerError)
		return
	}

	if err := writeAll(writer, body); err != nil {
		proxy.logger.Printf("write http status: %v", err)
	}
}

func (proxy *Proxy) apiStatusResponse(ctx context.Context) ([]byte, error) {
	key := statusCacheKey{api: true}

	if data, ok := proxy.cachedStatus(key); ok {
		return data, nil
	}

	return proxy.loadStatus(ctx, key, func(statuses map[string]serverStatus) ([]byte, error) {
		data, err := json.Marshal(proxy.buildAPIStatus(statuses))
		if err != nil {
			return nil, err
		}

		return append(data, '\n'), nil
	})
}

func (proxy *Proxy) buildAPIStatus(servers map[string]serverStatus) apiStatusResponse {
	status := apiStatusResponse{
		Players: []Player{},
		Servers: make(map[string]apiServer, len(servers)),
	}

	players := []Player{}
	for name, server := range servers {
		tunnel := proxy.tunnel(name)

		maxCount := 0
		if tunnel != nil {
			maxCount = tunnel.maxCount(server)
		} else if server.Online {
			maxCount = server.Players.Max
		}
		status.Max += maxCount

		entry := apiServer{
			Online:      server.Online,
			Version:     server.Version.Name,
			Protocol:    server.Version.Protocol,
			OnlineCount: server.Players.Online,
			MaxCount:    maxCount,
			Players:     nonNilPlayers(server.Players.Sample),
		}

		if server.Online {
			status.Online += server.Players.Online
			players = append(players, server.Players.Sample...)
		} else {
			entry.Error = proxy.config.Messages.StatusUnavailable
		}

		status.Servers[name] = entry
	}

	sortPlayers(players)
	status.Players = players

	return status
}
