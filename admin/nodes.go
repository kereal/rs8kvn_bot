package admin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/config"
	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/logger"
	"github.com/kereal/rs8kvn_bot/internal/service"
	"github.com/kereal/rs8kvn_bot/internal/xui"

	"go.uber.org/zap"
)

// NodeStore is the narrow contract of the "Nodes" screen. The concrete
// *database.Service satisfies it. CreateNodeAdmin wraps the bot's CreateNode
// with validation and auditing; GetNodeByID returns the node in full (with
// the token) for the health ping — the token does not go into the response.
type NodeStore interface {
	ListNodeOverviews(ctx context.Context) ([]database.NodeOverview, error)
	GetNodeOverview(ctx context.Context, id uint) (database.NodeOverview, error)
	CreateNodeAdmin(ctx context.Context, node *database.Node) error
	UpdateNodeAdmin(ctx context.Context, node *database.Node) error
	DeleteNode(ctx context.Context, id uint) (database.Node, error)
	ReplacePlanNodes(ctx context.Context, planID uint, nodeIDs []uint) ([]uint, error)
	GetPlanNodeIDs(ctx context.Context, planID uint) ([]uint, error)
	GetNodeByID(ctx context.Context, id uint) (*database.Node, error)
}

// nodeItem is the response DTO. api_token never gets into the DTO (P16):
// instead of the secret — has_api_token.
type nodeItem struct {
	ID                 uint      `json:"id"`
	Name               string    `json:"name"`
	Type               string    `json:"type"`
	Host               string    `json:"host"`
	SubscriptionURL    string    `json:"subscription_url"`
	InboundIDs         []int     `json:"inbound_ids"`
	IsActive           bool      `json:"is_active"`
	HasAPIToken        bool      `json:"has_api_token"`
	PlansCount         int64     `json:"plans_count"`
	SubscriptionsCount int64     `json:"subscriptions_count"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// nodePayload is the body of create/PUT. Write-only: it is never serialized.
// In PUT an empty api_token means "do not change".
type nodePayload struct {
	Name            string `json:"name"`
	Type            string `json:"type"`
	Host            string `json:"host"`
	SubscriptionURL string `json:"subscription_url"`
	InboundIDs      []int  `json:"inbound_ids"`
	APIToken        string `json:"api_token"`
	IsActive        bool   `json:"is_active"`
}

func (s *Server) handleListNodes(w http.ResponseWriter, r *http.Request) {
	rows, err := s.nodes.ListNodeOverviews(r.Context())
	if err != nil {
		s.writeStoreError(w, "list nodes", err)

		return
	}

	items := make([]nodeItem, 0, len(rows))
	for _, row := range rows {
		item, err := toNodeItem(row)
		if err != nil {
			s.writeStoreError(w, "list nodes", err)

			return
		}

		items = append(items, item)
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s *Server) handleCreateNode(w http.ResponseWriter, r *http.Request) {
	payload, ok := decodeNodePayload(w, r)
	if !ok {
		return
	}

	node := payloadToNode(payload)

	err := s.nodes.CreateNodeAdmin(r.Context(), node)
	if err != nil {
		s.writeStoreError(w, "create node", err)

		return
	}

	s.refreshNodeRuntime(r.Context(), "create node")

	writeNode(w, http.StatusCreated, s, r, node.ID)
}

func (s *Server) handleUpdateNode(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	payload, ok := decodeNodePayload(w, r)
	if !ok {
		return
	}

	node := payloadToNode(payload)
	node.ID = id

	err := s.nodes.UpdateNodeAdmin(r.Context(), node)
	if err != nil {
		s.writeStoreError(w, "update node", err)

		return
	}

	s.refreshNodeRuntime(r.Context(), "update node")

	writeNode(w, http.StatusOK, s, r, id)
}

func (s *Server) handleDeleteNode(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	node, err := s.nodes.DeleteNode(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, "delete node", err)

		return
	}

	// The runtime snapshot is updated only after the row is physically deleted:
	// the 409 in_use guard above has already cut off referencing nodes.
	s.refreshNodeRuntime(r.Context(), "delete node")

	// The deleted row without counters (they were zeroed together with the
	// dependencies): the UI shows exactly what was deleted.
	item, err := toNodeItem(database.NodeOverview{Node: node})
	if err != nil {
		s.writeStoreError(w, "delete node", err)

		return
	}

	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleGetPlanNodes(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	ids, err := s.nodes.GetPlanNodeIDs(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, "list plan nodes", err)

		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"node_ids": ids})
}

func (s *Server) handlePutPlanNodes(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	payload, ok := decodePlanNodesPayload(w, r)
	if !ok {
		return
	}

	ids, err := s.nodes.ReplacePlanNodes(r.Context(), id, payload.NodeIDs)
	if err != nil {
		s.writeStoreError(w, "replace plan nodes", err)

		return
	}

	// DB-setup phase for the existing active subscriptions of a plan: new nodes
	// -> pending_add, removed -> pending_remove. The error is returned to the
	// operator: without it the worker has nothing to retry (external delivery is
	// best-effort inside).
	if s.planNodesReconciler != nil {
		err = s.planNodesReconciler.ReconcilePlanSubscriptions(r.Context(), id)
		if err != nil {
			s.writeStoreError(w, "reconcile plan subscriptions", err)

			return
		}
	}

	if ids == nil {
		ids = []uint{}
	}

	writeJSON(w, http.StatusOK, map[string]any{"node_ids": ids})
}

// refreshNodeRuntime rebuilds the runtime client registry after the node DB
// mutation is committed. The mutation has already happened, so the error is
// not turned into a 500 for the operator (otherwise "done on the server, error
// in the panel"): it is logged, and the next mutation or restart restores the
// snapshot.
func (s *Server) refreshNodeRuntime(ctx context.Context, op string) {
	if s.nodeRuntime == nil {
		return
	}

	err := s.nodeRuntime.SyncNodeRuntime(ctx)
	if err != nil {
		logger.Warn("admin: failed to refresh node runtime after "+op, zap.Error(err))
	}
}

// nodeHealthResult is the result of manual diagnostics. A network error is
// data, not a protocol error: the handler answers 200 with available:false.
type nodeHealthResult struct {
	Available bool   `json:"available"`
	LatencyMS int64  `json:"latency_ms"`
	Error     string `json:"error,omitempty"`
	CheckedAt string `json:"checked_at"`
}

func (s *Server) handleNodeHealth(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}

	node, err := s.nodes.GetNodeByID(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, "load node for health", err)

		return
	}

	if node.Type != database.NodeType3xUI {
		writeErrorDetails(w, http.StatusBadRequest, "validation", "health check is not supported for this node type",
			map[string]any{"type": "health not supported for this node type"})

		return
	}

	if strings.TrimSpace(node.APIToken) == "" {
		writeErrorDetails(w, http.StatusBadRequest, "validation", "api_token is not set",
			map[string]any{"api_token": "not set"})

		return
	}

	writeJSON(w, http.StatusOK, s.checkNodeHealth(r, node))
}

// checkNodeHealth pings the panel with the ready-made xui.Client.Ping — the
// network code is not duplicated. No new HTTP client is opened: NewClient
// builds a client with the same transport as provisioning.
func (s *Server) checkNodeHealth(r *http.Request, node *database.Node) nodeHealthResult {
	result := nodeHealthResult{CheckedAt: time.Now().UTC().Format(time.RFC3339)}

	// A bad host is a diagnostics result (available:false), not an API error.
	client, err := xui.NewClient(node.Host, node.APIToken)
	if err != nil {
		result.Error = sanitizeNodeHealthError(err.Error(), node)

		return result
	}

	ctx, cancel := context.WithTimeout(r.Context(), config.XUIRequestTimeout)
	defer cancel()

	start := time.Now()

	err = client.Ping(ctx)
	result.LatencyMS = time.Since(start).Milliseconds()

	if err != nil {
		result.Error = sanitizeNodeHealthError(err.Error(), node)

		return result
	}

	result.Available = true

	return result
}

// NodeLiveSource is the narrow service contract for the live read on the node
// detail page (SetNodeLiveSource). Like /traffic for subscriptions: the only
// endpoint of the "Nodes" screen that polls panels, so it is separate and is
// not part of NodeStore.
type NodeLiveSource interface {
	GetNodeLive(ctx context.Context, nodeID uint) (*service.NodeLiveInfo, error)
}

// nodeLiveResult is the response DTO of GET /admin/api/nodes/{id}/live.
type nodeLiveResult struct {
	NodeID        uint   `json:"node_id"`
	Available     bool   `json:"available"`
	PingLatencyMS int64  `json:"ping_latency_ms"`
	PingError     string `json:"ping_error,omitempty"`
	Clients       int    `json:"clients"`
	Disabled      int    `json:"disabled"`
	TrafficBytes  int64  `json:"traffic_bytes"`
	// LastOnline is unix ms from the panel, 0 = no data.
	LastOnline int64 `json:"last_online"`
}

// SetNodeLiveSource wires the live node read for the node detail page. Without
// it the endpoint answers 503: polling panels is a heavy call, the rest of the
// screen works without it.
func (s *Server) SetNodeLiveSource(src NodeLiveSource) {
	s.nodeLive = src
}

// handleNodeLive answers for the live data of a node: a panel ping and the
// total traffic of its active clients. Best-effort: an unavailable panel is
// data (available:false), not a protocol error.
func (s *Server) handleNodeLive(w http.ResponseWriter, r *http.Request) {
	if s.nodeLive == nil {
		writeError(w, http.StatusServiceUnavailable, "internal",
			"node live service is not wired into the panel")

		return
	}

	id, ok := pathID(w, r)
	if !ok {
		return
	}

	// 404 for an unknown node — a sentinel from the store; live polling goes on.
	_, err := s.nodes.GetNodeByID(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, "load node for live", err)

		return
	}

	info, err := s.nodeLive.GetNodeLive(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, "node live", err)

		return
	}

	writeJSON(w, http.StatusOK, nodeLiveResult{
		NodeID:        info.NodeID,
		Available:     info.Available,
		PingLatencyMS: info.PingLatencyMS,
		PingError:     info.PingError,
		Clients:       info.Clients,
		Disabled:      info.Disabled,
		TrafficBytes:  info.TrafficBytes,
		LastOnline:    info.LastOnline,
	})
}

// payloadToNode converts the request body into the model. inbound_ids is
// serialized as TEXT-JSON; api_token is passed as is — an empty string in PUT
// means "do not change" and is handled in the repository.
func payloadToNode(payload *nodePayload) *database.Node {
	return &database.Node{
		Name:            payload.Name,
		Type:            database.NodeType(payload.Type),
		Host:            payload.Host,
		APIToken:        payload.APIToken,
		SubscriptionURL: payload.SubscriptionURL,
		InboundIDs:      database.EncodeInboundIDs(payload.InboundIDs),
		IsActive:        payload.IsActive,
	}
}

func toNodeItem(row database.NodeOverview) (nodeItem, error) {
	inbounds, err := database.ParseInboundIDs(row.InboundIDs)
	if err != nil {
		return nodeItem{}, err
	}

	return nodeItem{
		ID:                 row.ID,
		Name:               row.Name,
		Type:               string(row.Type),
		Host:               row.Host,
		SubscriptionURL:    row.SubscriptionURL,
		InboundIDs:         inbounds,
		IsActive:           row.IsActive,
		HasAPIToken:        row.APIToken != "",
		PlansCount:         row.PlansCount,
		SubscriptionsCount: row.SubscriptionsCount,
		CreatedAt:          row.CreatedAt,
		UpdatedAt:          row.UpdatedAt,
	}, nil
}

// writeNode builds the DTO from the fresh row (counters, timestamps, current
// token flag) — one SELECT per mutation, no N+1.
func writeNode(w http.ResponseWriter, status int, s *Server, r *http.Request, id uint) {
	row, err := s.nodes.GetNodeOverview(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, "load node", err)

		return
	}

	item, err := toNodeItem(row)
	if err != nil {
		s.writeStoreError(w, "load node", err)

		return
	}

	writeJSON(w, status, item)
}

func decodeNodePayload(w http.ResponseWriter, r *http.Request) (*nodePayload, bool) {
	var payload nodePayload

	ok := decodeJSONBody(w, r, &payload)

	return &payload, ok
}

func decodePlanNodesPayload(w http.ResponseWriter, r *http.Request) (*planNodesPayload, bool) {
	var payload planNodesPayload

	ok := decodeJSONBody(w, r, &payload)

	return &payload, ok
}

// planNodesPayload is the body of PUT /admin/api/plans/{id}/nodes: a full
// replacement of the plan's node set.
type planNodesPayload struct {
	NodeIDs []uint `json:"node_ids"`
}

// decodeJSONBody decodes the JSON body with a size limit, DisallowUnknownFields
// (P4) and a refusal of a JSON tail after the document. Content-Type, if set,
// must be application/json (P4); everything else — 415, so that a malformed
// client does not think the request was accepted.
func decodeJSONBody(w http.ResponseWriter, r *http.Request, target any) bool {
	if ct := strings.TrimSpace(strings.ToLower(r.Header.Get("Content-Type"))); !strings.HasPrefix(ct, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")

		return false
	}

	body := http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()

	err := dec.Decode(target)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")

		return false
	}

	// Reject trailing data so a malformed client cannot think it succeeded.
	_, err = dec.Token()
	if err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")

		return false
	}

	return true
}

// writeErrorDetails adds details to the standard error envelope (P9).
func writeErrorDetails(w http.ResponseWriter, status int, code, message string, details map[string]any) {
	writeJSON(w, status, map[string]any{"code": code, "message": message, "details": details})
}

// writeNodeInvalidError outputs a validation error with details{field: reason}.
func writeNodeInvalidError(w http.ResponseWriter, err error) {
	var fieldErr *database.NodeFieldError
	if errors.As(err, &fieldErr) {
		writeErrorDetails(w, http.StatusBadRequest, "validation", err.Error(),
			map[string]any{fieldErr.Field: fieldErr.Reason})

		return
	}

	writeError(w, http.StatusBadRequest, "validation", err.Error())
}

// writeNodeInUseError outputs 409 in_use with the dependency counters in
// details.
func writeNodeInUseError(w http.ResponseWriter, err error) {
	var inUse *database.NodeInUseError
	if errors.As(err, &inUse) && len(inUse.Details) > 0 {
		details := make(map[string]any, len(inUse.Details))
		for key, value := range inUse.Details {
			details[key] = value
		}

		writeErrorDetails(w, http.StatusConflict, "in_use", err.Error(), details)

		return
	}

	writeError(w, http.StatusConflict, "in_use", err.Error())
}
