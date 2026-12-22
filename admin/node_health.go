package admin

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/config"
	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/sanitize"
	"github.com/kereal/rs8kvn_bot/internal/xui"
)

const (
	// nodeHealthCheckConcurrency limits simultaneous pings: panels of one admin
	// must not receive a burst of requests.
	nodeHealthCheckConcurrency = 4
	// nodeHealthCheckTimeout is the total budget of a manual run. Nodes that did
	// not answer in time stay available:false and never hold the request open.
	nodeHealthCheckTimeout = 20 * time.Second
	// nodeHealthCheckErrorLimit is the length of the error text in the response.
	nodeHealthCheckErrorLimit = 200
)

// nodeHealthItem is the result of checking one node. A network error is data
// (available:false), not a protocol error.
type nodeHealthItem struct {
	NodeID    uint   `json:"node_id"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Available bool   `json:"available"`
	LatencyMS int64  `json:"latency_ms"`
	// Supported reports whether the node type has a health client (3x-ui with a
	// token). For proxman/fetch no check is performed and that is not a failure.
	Supported bool   `json:"supported"`
	Error     string `json:"error,omitempty"`
}

// nodeHealthCheckResponse is the summary result of a manual run. checked_at =
// null in GET while the check has never been started.
type nodeHealthCheckResponse struct {
	CheckedAt   *time.Time       `json:"checked_at"`
	Items       []nodeHealthItem `json:"items"`
	Total       int              `json:"total"`
	Unavailable int              `json:"unavailable"`
	Unsupported int              `json:"unsupported"`
}

// SetNodeHealthLast stores the last result only in the process memory: health
// is manual diagnostics, not a domain fact, and it is not written to the DB.
func (s *Server) setNodeHealthLast(result nodeHealthCheckResponse) {
	s.nodeHealthMu.Lock()
	defer s.nodeHealthMu.Unlock()

	s.nodeHealthLast = &result
}

func (s *Server) lastNodeHealth() nodeHealthCheckResponse {
	s.nodeHealthMu.Lock()
	defer s.nodeHealthMu.Unlock()

	if s.nodeHealthLast == nil {
		return nodeHealthCheckResponse{Items: []nodeHealthItem{}}
	}

	return *s.nodeHealthLast
}

// handleNodeHealthCheck checks all nodes manually. POST, because this is an
// operator action (network calls), and there is no background polling.
func (s *Server) handleNodeHealthCheck(w http.ResponseWriter, r *http.Request) {
	rows, err := s.nodes.ListNodeOverviews(r.Context())
	if err != nil {
		s.writeStoreError(w, "list nodes for health check", err)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), nodeHealthCheckTimeout)
	defer cancel()

	items := make([]nodeHealthItem, len(rows))
	sem := make(chan struct{}, nodeHealthCheckConcurrency)

	var wg sync.WaitGroup

	for i := range rows {
		node := rows[i].Node
		items[i] = nodeHealthItem{NodeID: node.ID, Name: node.Name, Type: string(node.Type)}

		if !nodeHealthSupported(&node) {
			items[i].Error = "проверка не поддерживается для этого типа ноды"
			continue
		}

		items[i].Supported = true

		wg.Add(1)

		go func(idx int, target database.Node) {
			defer wg.Done()

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				items[idx].Error = "превышен общий таймаут проверки"
				return
			}

			items[idx].Available, items[idx].LatencyMS, items[idx].Error = pingNode(ctx, &target)
		}(i, node)
	}

	wg.Wait()

	result := nodeHealthCheckResponse{Items: items, Total: len(items)}
	for _, item := range items {
		if item.Supported && !item.Available {
			result.Unavailable++
		}
		if !item.Supported {
			result.Unsupported++
		}
	}

	checkedAt := time.Now().UTC()
	result.CheckedAt = &checkedAt
	s.setNodeHealthLast(result)

	writeJSON(w, http.StatusOK, result)
}

// handleNodeHealthLast returns the last result of this process. After a panel
// restart there is no result: health is not persisted.
func (s *Server) handleNodeHealthLast(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.lastNodeHealth())
}

// nodeHealthSupported: only 3x-ui with a token can be pinged. proxman/fetch
// are polled differently — no health client is called for them.
func nodeHealthSupported(node *database.Node) bool {
	return node.Type == database.NodeType3xUI && strings.TrimSpace(node.APIToken) != ""
}

// pingNode pings the panel with the ready-made xui.Client.Ping. It returns
// data, not an error: the unavailability of one node does not break the
// summary run.
func pingNode(ctx context.Context, node *database.Node) (bool, int64, string) {
	client, err := xui.NewClient(node.Host, node.APIToken)
	if err != nil {
		return false, 0, sanitizeNodeHealthError(err.Error(), node)
	}

	pingCtx, cancel := context.WithTimeout(ctx, config.XUIRequestTimeout)
	defer cancel()

	start := time.Now()
	err = client.Ping(pingCtx)
	latency := time.Since(start).Milliseconds()

	if err != nil {
		return false, latency, sanitizeNodeHealthError(err.Error(), node)
	}

	return true, latency, ""
}

// sanitizeNodeHealthError strips secrets from the error text: the panel token
// and credentials in the host URL. The error text is a free-form HTTP client
// string and cannot be exposed as is. The scrubbing itself is shared with the
// live node card (internal/sanitize); only the length limit is added here for
// the panel.
func sanitizeNodeHealthError(message string, node *database.Node) string {
	message = sanitize.NodeError(message, node.APIToken)

	runes := []rune(message)
	if len(runes) > nodeHealthCheckErrorLimit {
		message = string(runes[:nodeHealthCheckErrorLimit]) + "…"
	}

	return message
}
