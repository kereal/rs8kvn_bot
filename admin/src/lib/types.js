// Admin API response types — JSDoc typedefs only, the module has no runtime
// (export {} makes the file an ES module, types are available as import('./types.js').Plan).
//
// Source of truth for each row's key set — the expectations in
// admin/contract_test.go (TestAPI_Contract_KeySets): changing a key requires
// a deliberate edit in both places. Value types come from the json tags of the
// DTOs in admin/*.go: time.Time -> string (RFC3339), *time.Time -> string|null,
// json.RawMessage -> any (arbitrary JSON).
//
// Annotating the row container in a view (e.g.
// `/** @type {import('../lib/types.js').Plan[]} */ let items = $state([])`)
// turns a row.total_count typo into a svelte-check error: checkJs does not
// validate field names on untyped objects, and the class of two real panel
// bugs is exactly silent typos in a field name.

/** Envelope of any list endpoint (except plans: they have no total). @template T @typedef {{items: T[], total: number}} ListEnvelope */

/**
 * GET /admin/api/plans — plan list row (admin/plans.go planItem).
 * @typedef {object} Plan
 * @property {number} id
 * @property {string} name
 * @property {boolean} is_active
 * @property {number} devices_limit
 * @property {number} traffic_limit
 * @property {number} products_count
 * @property {number} subscriptions_count
 * @property {string} created_at
 * @property {string} updated_at
 */

/** Envelope of GET /admin/api/plans: total is not returned (admin/plans.go). @typedef {{items: Plan[]}} PlanListEnvelope */

/**
 * GET /admin/api/trials — latest trial requests (admin/trials.go).
 * @typedef {{id: number, ip: string, created_at: string}} TrialRequestItem
 */
/**
 * @typedef {{items: TrialRequestItem[], total: number}} TrialRequestsResponse
 */
/**
 * @typedef {{requests_24h: number, unique_ips_24h: number, top_ips: Array<{ip: string, count: number}>}} TrialRequestsStats
 */

/**
 * GET /admin/api/nodes/{id}/live — live poll of the node panel (admin/nodes.go).
 * @typedef {{node_id: number, available: boolean, ping_latency_ms: number, ping_error?: string, clients: number, disabled: number, traffic_bytes: number, last_online: number}} NodeLiveResponse
 */

/**
 * GET /admin/api/broadcasts/{id} — parsed delivery_report (admin/broadcasts.go).
 * @typedef {{telegram_id: number, error: string}} BroadcastSendError
 */

/**
 * GET /admin/api/revenue?days=N[&currency=RUB] — revenue aggregate (admin/revenue.go).
 * days — exactly N UTC dates, oldest to newest, last = today, empty days are zeros.
 * All amounts, paid order counts and average check belong strictly to a single
 * currency and currencies are never mixed. canceled/expired — general operating
 * counters for the period. currency — the requested currency, or the server's
 * auto choice (RUB if any paid order is RUB, else the first alphabetically),
 * or "" when no currency was requested and there are no paid orders.
 * currencies — all payment and refund currencies of the period regardless of choice.
 * revenue_cents — legacy name of gross (equals gross_revenue_cents); gross —
 * payments of the period, refunded — refunds/chargebacks that happened in the
 * period, net = gross - refunded (can be negative). refund_count — all
 * refunds, chargeback_count — how many of them are chargeback_received.
 * @typedef {object} RevenueResponse
 * @property {{date: string, orders: number, revenue_cents: number}[]} days
 * @property {{paid_orders: number, revenue_cents: number, gross_revenue_cents: number, avg_check_cents: number, canceled: number, expired: number, refunded_cents: number, net_revenue_cents: number, refund_count: number, chargeback_count: number}} totals
 * @property {string} currency — currency of the sample (see above)
 * @property {string[]} currencies — payment and refund currencies of the period
 */

/**
 * Financial refund for an order, from the audit log (admin/orders.go orderRefund).
 * downgraded — the subscription was downgraded to free in the same transaction.
 * @typedef {object} OrderRefund
 * @property {string} event — payment_refunded | payment_auto_refunded | chargeback_received
 * @property {number} amount_cents
 * @property {string} currency
 * @property {boolean} downgraded
 * @property {string} actor_type
 * @property {string} created_at
 */

/**
 * GET /admin/api/nodes — node list row (admin/nodes.go nodeItem).
 * @typedef {object} Node
 * @property {number} id
 * @property {string} name
 * @property {string} type
 * @property {string} host
 * @property {string} subscription_url
 * @property {number[]} inbound_ids
 * @property {boolean} is_active
 * @property {boolean} has_api_token
 * @property {number} plans_count
 * @property {number} subscriptions_count
 * @property {string} created_at
 * @property {string} updated_at
 */

/**
 * GET /admin/api/products — product list row (admin/products.go productItem).
 * @typedef {object} Product
 * @property {number} id
 * @property {number} plan_id
 * @property {string} plan_name
 * @property {string} name
 * @property {number} duration_days
 * @property {number} price_cents
 * @property {string} currency
 * @property {boolean} is_active
 * @property {number} subscriptions_count
 * @property {number} orders_count
 * @property {string} created_at
 * @property {string} updated_at
 */

/**
 * GET /admin/api/invites — invite list row (admin/invites.go inviteItem).
 * @typedef {object} Invite
 * @property {string} code
 * @property {number} referrer_tg_id
 * @property {number} referred_count
 * @property {number} subscriptions_count
 * @property {string} created_at
 */

/**
 * GET /admin/api/orders — order list row (admin/orders.go orderItem).
 * @typedef {object} Order
 * @property {number} id
 * @property {number} subscription_id
 * @property {number} telegram_id
 * @property {string} plan_name
 * @property {string} product_name
 * @property {number} duration_days
 * @property {string} status
 * @property {number} amount_cents
 * @property {string} currency
 * @property {string} payment_provider
 * @property {string} provider_payment_id
 * @property {string} created_at
 * @property {string|null} paid_at
 * @property {string|null} activated_at
 * @property {boolean} payment_creation_uncertain
 * @property {number|null} callback_amount_cents
 * @property {number|null} provider_fee_cents
 */

/**
 * GET /admin/api/orders/{id} — order detail: the list row plus heavy fields
 * (admin/orders.go orderDetail, embedding orderItem).
 * @typedef {object} OrderDetail
 * @property {number} id
 * @property {number} subscription_id
 * @property {number} telegram_id
 * @property {string} plan_name
 * @property {string} product_name
 * @property {number} duration_days
 * @property {string} status
 * @property {number} amount_cents
 * @property {string} currency
 * @property {string} payment_provider
 * @property {string} provider_payment_id
 * @property {string} created_at
 * @property {string|null} paid_at
 * @property {string|null} activated_at
 * @property {boolean} payment_creation_uncertain
 * @property {number|null} callback_amount_cents
 * @property {number|null} provider_fee_cents
 * @property {number} product_id
 * @property {string|null} expires_at
 * @property {string|null} payment_expires_at
 * @property {string} payment_url
 * @property {OrderRefund[]} refunds
 */

/**
 * GET /admin/api/broadcasts — broadcast list row (admin/broadcasts.go broadcastItem).
 * @typedef {object} Broadcast
 * @property {number} id
 * @property {string} name
 * @property {string} status
 * @property {string|null} planned_at
 * @property {string|null} started_at
 * @property {string|null} finished_at
 * @property {number} recipients_total
 * @property {number} sent_count
 * @property {number} blocked_count
 * @property {number} unreachable_count
 * @property {number} failed_count
 * @property {string} last_error
 * @property {string|null} retry_at
 * @property {string} created_at
 */

/**
 * GET /admin/api/broadcasts/{id} — broadcast detail: the list row plus text,
 * filters and a preview of delivery errors (admin/broadcasts.go broadcastDetail).
 * snapshot_taken must be present even when false — a badge depends on it (contract_test.go).
 * @typedef {object} BroadcastDetail
 * @property {number} id
 * @property {string} name
 * @property {string} status
 * @property {string|null} planned_at
 * @property {string|null} started_at
 * @property {string|null} finished_at
 * @property {number} recipients_total
 * @property {number} sent_count
 * @property {number} blocked_count
 * @property {number} unreachable_count
 * @property {number} failed_count
 * @property {string} last_error
 * @property {string|null} retry_at
 * @property {string} created_at
 * @property {any} filters
 * @property {string} filters_text
 * @property {string} message_text
 * @property {number} retry_count
 * @property {boolean} snapshot_taken
 * @property {{telegram_id: number, error: string}[]} errors_preview
 */

/**
 * POST /admin/api/broadcasts/preview — a fragment of the message, parsed the
 * same way Telegram would render it (internal/utils ParseMarkdownV2). type "pre"
 * is a code block, a non-empty url is a clickable link.
 * @typedef {object} MarkdownRun
 * @property {'text'|'pre'} type
 * @property {string} text
 * @property {string} url
 * @property {boolean} bold
 * @property {boolean} italic
 * @property {boolean} strike
 * @property {boolean} code
 */

/**
 * POST /admin/api/broadcasts/preview — preview before sending: the exact
 * audience size, filter description, schedule and message text.
 * @typedef {object} BroadcastPreview
 * @property {number} audience_count
 * @property {string} filters_text
 * @property {string|null} planned_at
 * @property {MarkdownRun[]} message_runs
 */

/**
 * GET /admin/api/audit — audit log row (admin/audit.go auditItem).
 * @typedef {object} AuditEntry
 * @property {number} id
 * @property {string} entity_type
 * @property {string|null} entity_id
 * @property {string} event
 * @property {string} actor_type
 * @property {string|null} actor_id
 * @property {string} created_at
 * @property {any} details
 */

/**
 * GET /admin/api/audit/{id} — expanded row: adds the old/new state
 * (admin/audit.go auditDetail).
 * @typedef {object} AuditDetail
 * @property {number} id
 * @property {string} entity_type
 * @property {string|null} entity_id
 * @property {string} event
 * @property {string} actor_type
 * @property {string|null} actor_id
 * @property {string} created_at
 * @property {any} details
 * @property {any} old_state
 * @property {any} new_state
 */

/** GET /admin/api/audit/events — registry of filter values (admin/audit.go). @typedef {{events: string[], entity_types: string[], actor_types: string[]}} AuditRegistry */

/**
 * GET /admin/api/payment/config — the active payment mode (admin/payment.go).
 * No secrets: the provider and the capability list of currencies come from the
 * domain rule. When the mode is not passed (panel without config), provider is
 * empty and the list is [].
 * @typedef {object} PaymentConfig
 * @property {string} provider — telegram_stars | platega | ""
 * @property {boolean} enabled
 * @property {string[]} supported_currencies
 */

/**
 * GET /admin/api/sync-queue — one subscription↔node pair in the queue
 * (admin/sync_queue.go syncQueueItem). last_error is truncated server-side
 * (300 chars) and may be null.
 * @typedef {object} SyncQueueRow
 * @property {number} subscription_id
 * @property {number} telegram_id
 * @property {string} subscription_id_public
 * @property {number} node_id
 * @property {string} node_name
 * @property {string} status — pending_add | pending_update | pending_remove
 * @property {number} retry_count
 * @property {string|null} retry_at
 * @property {string|null} last_error
 * @property {string} updated_at
 */

/**
 * GET /admin/api/subscriptions — subscription list row
 * (admin/subscriptions.go subscriptionItem).
 * @typedef {object} Subscription
 * @property {number} id
 * @property {number} telegram_id
 * @property {string} username
 * @property {string} subscription_id
 * @property {string} status
 * @property {number|null} plan_id
 * @property {string} plan_name
 * @property {string|null} expires_at
 * @property {string|null} last_request
 * @property {number} nodes_active
 * @property {number} nodes_total
 * @property {string} created_at
 * @property {string} updated_at
 */

/**
 * Subscription-to-node binding — node table row in the subscription detail
 * (admin/subscriptions.go subscriptionNode).
 * @typedef {object} SubscriptionNode
 * @property {number} node_id
 * @property {string} node_name
 * @property {string} status
 * @property {string|null} last_error
 */

/**
 * GET /admin/api/subscriptions/{id} — subscription detail: the list row plus
 * heavy fields and node bindings (admin/subscriptions.go subscriptionDetail).
 * devices/ips — pre-validated JSON from the web server, passed through as is.
 * @typedef {object} SubscriptionDetail
 * @property {number} id
 * @property {number} telegram_id
 * @property {string} username
 * @property {string} subscription_id
 * @property {string} status
 * @property {number|null} plan_id
 * @property {string} plan_name
 * @property {string|null} expires_at
 * @property {string|null} last_request
 * @property {number} nodes_active
 * @property {number} nodes_total
 * @property {string} created_at
 * @property {string} updated_at
 * @property {any} devices
 * @property {any} ips
 * @property {number|null} product_id
 * @property {number|null} duration_days
 * @property {number} price_paid_cents
 * @property {string} currency
 * @property {string|null} started_at
 * @property {number} reminders_sent
 * @property {number} traffic_reminders_sent
 * @property {number|null} referred_by
 * @property {string} invite_code
 * @property {string} sub_url
 * @property {SubscriptionNode[]} nodes
 * @property {number} delivered_count
 * @property {number[]} blocked
 * @property {number[]} unreachable
 * @property {BroadcastSendError[]} errors
 */

/**
 * POST /admin/api/subscriptions/{id}/sync — subscription detail plus a warning
 * that appears only on partial failure (admin/subscriptions_sync.go).
 * @typedef {object} SyncResponse
 * @property {SubscriptionDetail|null} subscription
 * @property {string} [warning]
 */

/** POST /admin/api/subscriptions/{id}/reset-traffic (admin/subscriptions.go). @typedef {{reset_nodes: number, failed_nodes?: number, warning?: string}} ResetTrafficResponse */

/** DELETE /admin/api/subscriptions/{id} (admin/subscriptions.go). @typedef {{id: number, deleted: boolean}} DeleteResponse */

/**
 * GET /admin/api/subscriptions/{id}/traffic — live traffic for the detail
 * card (admin/subscriptions.go subscriptionTraffic, service.TrafficInfo).
 * A separate lazy request: the subscription list does not call it.
 * @typedef {object} TrafficResponse
 * @property {number} used_gb
 * @property {number} limit_gb
 * @property {number} percentage
 * @property {boolean} unlimited — plan has no limit, nodes were not polled
 * @property {boolean} available — false: no node responded
 * @property {string} reset_info
 * @property {string} plan_name
 */

/**
 * GET /admin/api/overview — a snapshot of the Overview screen. Block key sets
 * are pinned by the "overview blocks" subtest in admin/contract_test.go.
 * @typedef {object} Overview
 * @property {{version: string, commit: string, build_time: string, uptime_seconds: number}} build
 * @property {{path: string, size_bytes: number}} database
 * @property {{total: number, by_status: {[status: string]: number}}} subscriptions
 * @property {{total: number}} nodes
 * @property {{total: number, by_status: {[status: string]: number}, pending_total: number, oldest_pending_at: string|null}} bindings
 * @property {{total: number, by_status: {[status: string]: number}, uncertain: number}} orders
 * @property {{total: number, by_status: {[status: string]: number}}} broadcasts
 * @property {{events_24h: number}} audit
 * @property {string|null} last_sub_request
 * @property {{total: number, days: Array<{date: string, count: number}>}} expiring
 */

/** POST /admin/api/nodes/{id}/health — a network error is available:false, not a protocol error (admin/nodes.go nodeHealthResult). @typedef {{available: boolean, latency_ms: number, error?: string, checked_at: string}} NodeHealth */

/**
 * Result of the summary manual node health check (admin/node_health.go).
 * @typedef {object} NodeHealthCheckItem
 * @property {number} node_id
 * @property {string} name
 * @property {string} type
 * @property {boolean} available
 * @property {number} latency_ms
 * @property {boolean} supported — false: the node type has no health client
 * @property {string} [error]
 */
/**
 * POST /admin/api/nodes/health/check and GET /admin/api/nodes/health — the last
 * run of this process; checked_at is null until a check has been started.
 * @typedef {object} NodeHealthCheck
 * @property {string|null} checked_at
 * @property {NodeHealthCheckItem[]} items
 * @property {number} total
 * @property {number} unavailable
 * @property {number} unsupported
 */

/** GET/PUT /admin/api/plans/{id}/nodes — the set of nodes bound to a plan (admin/nodes.go). @typedef {{node_ids: number[]}} PlanNodeIDs */

/** GET /admin/api/broadcasts/audience — audience size preview (admin/broadcasts.go). @typedef {{count: number}} AudienceCount */

/** POST /admin/api/broadcasts/{id}/deactivate-blocked (admin/broadcasts.go, service.DeactivationResult). @typedef {{targets: number, revoked: number, failed: number, error?: string}} DeactivateResult */

export {}
