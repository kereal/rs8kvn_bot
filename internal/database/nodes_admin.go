package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
)

// maxNodeNameLen — the upper bound of a node name (after trim).
const maxNodeNameLen = 100

// NodeOverview — a node with dependency counters for the list and the
// delete guards. Embedded so that Scan fills both the node fields and the
// counters in one SQL query.
type NodeOverview struct {
	Node `gorm:"embedded"`

	PlansCount         int64
	SubscriptionsCount int64
}

// nodeOverviewSelect — one SQL query for the whole list: correlated
// subqueries instead of N+1 (following ListPlanOverviews).
const nodeOverviewSelect = `nodes.id, nodes.name, nodes.is_active, nodes.host, nodes.api_token,
	nodes.inbound_ids, nodes.subscription_url, nodes.type, nodes.created_at, nodes.updated_at,
	(SELECT COUNT(*) FROM plan_nodes WHERE plan_nodes.node_id = nodes.id) AS plans_count,
	(SELECT COUNT(*) FROM subscription_nodes WHERE subscription_nodes.node_id = nodes.id) AS subscriptions_count`

// NodeFieldError — a validation error for a specific node field. The field
// lands in the details of the 400 response so the UI can highlight the
// right input.
type NodeFieldError struct {
	Field  string
	Reason string
}

func (e *NodeFieldError) Error() string { return e.Field + ": " + e.Reason }

func (e *NodeFieldError) Unwrap() error { return ErrNodeInvalid }

// NodeInUseError — the node cannot be deleted: dependent rows exist.
// Details carries the dependency counters ("plans", "subscriptions") for
// the 409 in_use response.
type NodeInUseError struct {
	Details map[string]int64
}

func (e *NodeInUseError) Error() string {
	return fmt.Sprintf("node is referenced by %d plan(s) and %d subscription(s)",
		e.Details["plans"], e.Details["subscriptions"])
}

func (e *NodeInUseError) Unwrap() error { return ErrNodeInUse }

// ParseInboundIDs parses nodes.inbound_ids (TEXT JSON-array of integers).
// Validation lives here, not in the handler: the screen is not the only
// caller.
func ParseInboundIDs(raw string) ([]int, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "[]"
	}

	// []json.RawMessage: a bare "null" and scalars must not pass as valid.
	var rawIDs []json.RawMessage

	err := json.Unmarshal([]byte(raw), &rawIDs)
	if err != nil {
		return nil, fmt.Errorf("must be a JSON array of integers: %w", err)
	}

	if rawIDs == nil {
		return nil, fmt.Errorf("must be a JSON array of integers")
	}

	ids := make([]int, 0, len(rawIDs))
	for _, rawID := range rawIDs {
		var id int

		err := json.Unmarshal(rawID, &id)
		if err != nil {
			return nil, fmt.Errorf("must be a JSON array of integers: %w", err)
		}

		if id < 0 {
			return nil, fmt.Errorf("must not contain negative values")
		}

		ids = append(ids, id)
	}

	return ids, nil
}

// EncodeInboundIDs serializes the inbound list into TEXT-JSON for
// nodes.inbound_ids.
func EncodeInboundIDs(ids []int) string {
	if len(ids) == 0 {
		return "[]"
	}

	data, err := json.Marshal(ids)
	if err != nil {
		// []int is always serialized; the branch is for symmetry with
		// ParseInboundIDs.
		return "[]"
	}

	return string(data)
}

// ListNodeOverviews returns all nodes (active and disabled) with the
// number of linked plans and subscriptions. One SQL query: the node list is
// dozens at most, pagination is not needed, N+1 is forbidden.
func (s *Service) ListNodeOverviews(ctx context.Context) ([]NodeOverview, error) {
	var rows []NodeOverview

	result := s.db.WithContext(ctx).
		Model(&Node{}).
		Select(nodeOverviewSelect).
		Order("nodes.id ASC").
		Scan(&rows)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to list node overviews: %w", result.Error)
	}

	return rows, nil
}

// GetNodeOverview returns one node with its dependency counters.
func (s *Service) GetNodeOverview(ctx context.Context, id uint) (NodeOverview, error) {
	var row NodeOverview

	result := s.db.WithContext(ctx).
		Model(&Node{}).
		Select(nodeOverviewSelect).
		Where("nodes.id = ?", id).
		Scan(&row)
	if result.Error != nil {
		return NodeOverview{}, fmt.Errorf("failed to get node overview %d: %w", id, result.Error)
	}

	if result.RowsAffected == 0 {
		return NodeOverview{}, fmt.Errorf("node %d: %w", id, ErrNodeNotFound)
	}

	return row, nil
}

// CreateNodeAdmin validates and inserts a node, then writes the audit.
// The existing CreateNode (nodes.go) remains a bot method without
// validation: the admin path wraps it so field checking lives in the
// repository.
func (s *Service) CreateNodeAdmin(ctx context.Context, node *Node) error {
	if node == nil {
		return fmt.Errorf("create node: %w", ErrNodeInvalid)
	}

	node.Name = strings.TrimSpace(node.Name)

	err := validateNodeFields(node)
	if err != nil {
		return fmt.Errorf("create node: %w", err)
	}

	err = s.CreateNode(ctx, node)
	if err != nil {
		return fmt.Errorf("create node: %w", err)
	}

	_ = s.insertAuditLogBestEffort(ctx, AuditNodeCreated(node))

	return nil
}

// UpdateNodeAdmin rewrites the mutable node fields. The node type cannot
// be changed: it defines the provisioning client, and existing
// subscription_nodes of this node are provisioned with the old type. An
// empty api_token means "do not change" — the secret is write-only, an
// empty token cannot be set through the panel.
func (s *Service) UpdateNodeAdmin(ctx context.Context, node *Node) error {
	if node == nil || node.ID == 0 {
		return fmt.Errorf("update node: %w", ErrNodeNotFound)
	}

	var before Node

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Where("id = ?", node.ID).First(&before).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("node %d: %w", node.ID, ErrNodeNotFound)
			}

			return fmt.Errorf("load node for update: %w", err)
		}

		if before.Type != node.Type {
			return fmt.Errorf("node %d: type %q is immutable: %w", node.ID, before.Type, ErrNodeTypeProtected)
		}

		node.Name = strings.TrimSpace(node.Name)

		err = validateNodeFields(node)
		if err != nil {
			return fmt.Errorf("update node: %w", err)
		}

		if node.APIToken == "" {
			node.APIToken = before.APIToken
		}

		// A targeted Updates(map), not Save: Save writes all columns wholesale,
		// and autoCreateTime does not protect created_at from being overwritten
		// with zero when the handler built a clean structure
		// (CreatedAt = time.Time{}). Here only updated_at is set.
		result := tx.Model(&Node{}).Where("id = ?", node.ID).Updates(map[string]any{
			"name":             node.Name,
			"is_active":        node.IsActive,
			"host":             node.Host,
			"api_token":        node.APIToken,
			"inbound_ids":      node.InboundIDs,
			"subscription_url": node.SubscriptionURL,
			"type":             node.Type,
		})
		if result.Error != nil {
			return fmt.Errorf("save node %d: %w", node.ID, result.Error)
		}

		if result.RowsAffected == 0 {
			return fmt.Errorf("node %d: %w", node.ID, ErrNodeNotFound)
		}

		return nil
	})
	if err != nil {
		return err
	}

	_ = s.insertAuditLogBestEffort(ctx, AuditNodeUpdated(&before, node))

	return nil
}

// DeleteNode deletes a node nothing references. plan_nodes will be deleted
// cascading with the node (a silent unlink), while the subscription_nodes
// FK without ON DELETE makes the DELETE fail — both cases are caught by
// the guard with counters.
func (s *Service) DeleteNode(ctx context.Context, id uint) (Node, error) {
	var deleted Node

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Where("id = ?", id).First(&deleted).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("node %d: %w", id, ErrNodeNotFound)
			}

			return fmt.Errorf("load node for delete: %w", err)
		}

		var plans, subscriptions int64

		err = tx.Model(&PlanNode{}).Where("node_id = ?", id).Count(&plans).Error
		if err != nil {
			return fmt.Errorf("count node plans: %w", err)
		}

		err = tx.Model(&SubscriptionNode{}).Where("node_id = ?", id).Count(&subscriptions).Error
		if err != nil {
			return fmt.Errorf("count node subscriptions: %w", err)
		}

		if plans > 0 || subscriptions > 0 {
			return &NodeInUseError{Details: map[string]int64{"plans": plans, "subscriptions": subscriptions}}
		}

		err = tx.Delete(&Node{}, id).Error
		if err != nil {
			// A race with an appearing dependency runs into the SQLite foreign key.
			if strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
				return fmt.Errorf("delete node %d: %w", id, ErrNodeInUse)
			}

			return fmt.Errorf("delete node %d: %w", id, err)
		}

		return nil
	})
	if err != nil {
		return Node{}, err
	}

	_ = s.insertAuditLogBestEffort(ctx, AuditNodeDeleted(&deleted))

	return deleted, nil
}

// ReplacePlanNodes replaces the plan's node set wholesale (idempotently):
// only unlinked nodes are deleted, only new ones are added — repeating the
// same set does not touch rows. A node with subscription_nodes can be
// unlinked: the panel changes the configuration, not the states
// (ADR-0002 §2), and the actual client removal is done by
// SyncService.ReconcilePlanNodes.
func (s *Service) ReplacePlanNodes(ctx context.Context, planID uint, nodeIDs []uint) ([]uint, error) {
	target := sortedUniqueIDs(nodeIDs)

	var (
		current []uint
		added   []uint
		removed []uint
	)

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var plan Plan

		err := tx.Where("id = ?", planID).First(&plan).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("plan %d: %w", planID, ErrPlanNotFound)
			}

			return fmt.Errorf("load plan %d: %w", planID, err)
		}

		if len(target) > 0 {
			var found []Node

			err = tx.Where("id IN ?", target).Find(&found).Error
			if err != nil {
				return fmt.Errorf("load nodes for plan %d: %w", planID, err)
			}

			if len(found) != len(target) {
				return &NodeFieldError{
					Field:  "node_ids",
					Reason: fmt.Sprintf("nodes not found: %s", missingIDs(target, found)),
				}
			}
		}

		err = tx.Model(&PlanNode{}).
			Where("plan_id = ?", planID).
			Order("node_id ASC").
			Pluck("node_id", &current).Error
		if err != nil {
			return fmt.Errorf("load plan nodes for plan %d: %w", planID, err)
		}

		removed = excludeIDs(current, target)
		added = excludeIDs(target, current)

		if len(removed) > 0 {
			err = tx.Where("plan_id = ? AND node_id IN ?", planID, removed).Delete(&PlanNode{}).Error
			if err != nil {
				return fmt.Errorf("unlink nodes from plan %d: %w", planID, err)
			}
		}

		for _, id := range added {
			err = tx.Create(&PlanNode{PlanID: planID, NodeID: id}).Error
			if err != nil {
				return fmt.Errorf("link node %d to plan %d: %w", id, planID, err)
			}
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	if len(added) > 0 || len(removed) > 0 {
		_ = s.insertAuditLogBestEffort(ctx, AuditPlanNodesChanged(planID, current, target, added, removed))
	}

	return target, nil
}

// GetPlanNodeIDs returns the identifiers of nodes linked to a plan.
// The name has no "Count": this is a list, not a counter.
func (s *Service) GetPlanNodeIDs(ctx context.Context, planID uint) ([]uint, error) {
	var plan Plan

	err := s.db.WithContext(ctx).Where("id = ?", planID).First(&plan).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("plan %d: %w", planID, ErrPlanNotFound)
		}

		return nil, fmt.Errorf("load plan %d: %w", planID, err)
	}

	var ids []uint

	err = s.db.WithContext(ctx).
		Model(&PlanNode{}).
		Where("plan_id = ?", planID).
		Order("node_id ASC").
		Pluck("node_id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list plan nodes for plan %d: %w", planID, err)
	}

	if ids == nil {
		ids = []uint{}
	}

	return ids, nil
}

// validateNodeFields checks the node fields for create/update. Rules shared
// by both operations: name, subscription_url, an allowed type, host for
// types with a panel, and a valid inbound_ids.
func validateNodeFields(node *Node) error {
	if node.Name == "" {
		return &NodeFieldError{Field: "name", Reason: "is required"}
	}

	if utf8.RuneCountInString(node.Name) > maxNodeNameLen {
		return &NodeFieldError{Field: "name", Reason: fmt.Sprintf("must be at most %d characters", maxNodeNameLen)}
	}

	if !isHTTPURL(node.SubscriptionURL) {
		return &NodeFieldError{Field: "subscription_url", Reason: "must be an http(s):// URL"}
	}

	switch node.Type {
	case NodeType3xUI, NodeTypeProxman:
		if !isHTTPURL(node.Host) {
			return &NodeFieldError{
				Field:  "host",
				Reason: fmt.Sprintf("must be an http(s):// URL for node type %q", node.Type),
			}
		}
	case NodeTypeFetch:
		// A fetch-type node reads subscription_url as the config source; host is
		// not needed.
	default:
		return &NodeFieldError{
			Field:  "type",
			Reason: fmt.Sprintf("must be one of %q, %q, %q", NodeType3xUI, NodeTypeProxman, NodeTypeFetch),
		}
	}

	_, err := ParseInboundIDs(node.InboundIDs)
	if err != nil {
		return &NodeFieldError{Field: "inbound_ids", Reason: err.Error()}
	}

	return nil
}

// isHTTPURL checks the http/https scheme and a non-empty host.
func isHTTPURL(raw string) bool {
	if raw == "" {
		return false
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}

	return (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.Host != ""
}

// sortedUniqueIDs removes duplicates and sorts the input set.
func sortedUniqueIDs(ids []uint) []uint {
	seen := make(map[uint]bool, len(ids))
	unique := make([]uint, 0, len(ids))

	for _, id := range ids {
		if !seen[id] {
			seen[id] = true
			unique = append(unique, id)
		}
	}

	slices.Sort(unique)

	return unique
}

// excludeIDs returns the elements of from that are absent from exclude
// (the order of from is preserved; both sets are already deduplicated).
func excludeIDs(from, exclude []uint) []uint {
	if len(from) == 0 || len(exclude) == 0 {
		return from
	}

	excluded := make(map[uint]bool, len(exclude))
	for _, id := range exclude {
		excluded[id] = true
	}

	rest := make([]uint, 0, len(from))
	for _, id := range from {
		if !excluded[id] {
			rest = append(rest, id)
		}
	}

	return rest
}

// missingIDs lists the identifiers from want that are not among found.
func missingIDs(want []uint, found []Node) string {
	present := make(map[uint]bool, len(found))
	for _, node := range found {
		present[node.ID] = true
	}

	missing := make([]uint, 0, len(want))
	for _, id := range want {
		if !present[id] {
			missing = append(missing, id)
		}
	}

	parts := make([]string, len(missing))
	for i, id := range missing {
		parts[i] = fmt.Sprintf("%d", id)
	}

	return strings.Join(parts, ", ")
}
