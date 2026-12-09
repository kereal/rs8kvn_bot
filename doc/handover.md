# Handover Summary — rs8kvn_bot

**Repo:** https://github.com/kereal/rs8kvn_bot
**Module:** `github.com/kereal/rs8kvn_bot` (Go 1.27+)
**Branch:** `dev` (GitFlow: `main` = production, `dev` = integration, feature branches from dev or `plans_and_pricing`)

---

## Architecture

### High-Level Component Diagram

```
┌─────────────────────────────────────────────────────────────────────┐
│                         Telegram Bot API                             │
└─────────────────────────────┬───────────────────────────────────────┘
                              │ GetUpdates (long polling)
                              ▼
┌─────────────────────────────────────────────────────────────────────┐
│                     cmd/bot/main.go (Entry Point)                    │
│  ┌────────────────────────────────────────────────────────────────┐ │
│  │ • Config loading                                                │ │
│  │ • Service initialization (DB, XUI, Bot, Web, Subserver)          │ │
│  │ • Graceful shutdown coordination (signal handling)              │ │
│  │ • Worker pool semaphore (10 concurrent handlers)                │ │
│  └────────────────────────────────────────────────────────────────┘ │
└─────────────────────────────┬───────────────────────────────────────┘
                              │
        ┌─────────────────────┼─────────────────────┐
        ▼                     ▼                     ▼
┌───────────────┐    ┌───────────────┐    ┌───────────────┐
│   Bot Layer   │    │  Web Layer    │    │  Background   │
│ internal/bot/ │    │  internal/web/│    │  Jobs         │
│               │    │               │    │               │
│ • Handler     │    │ • /healthz    │    │ • Backup      │
│ • Commands    │    │ • /readyz     │    │   (03:00)     │
│ • Callbacks   │    │ • /i/{code}   │    │ • Trial       │
│ • Cache       │    │ • /sub/{subID}│    │   cleanup     │
│ • RateLimit   │    │ • /metrics    │    │   (every 3h)  │
└───────────────┘    └───────────────┘    └───────────────┘
        │                     │                     │
        └─────────────────────┼─────────────────────┘
                              │
        ┌─────────────────────┼─────────────────────┐
        ▼                     ▼                     ▼
┌───────────────┐    ┌───────────────┐    ┌───────────────┐
│   Database    │    │   XUI Panel   │    │ External      │
│  SQLite DB    │    │  3x-ui API    │    │ Services      │
│               │    │               │    │               │
│ • Subscriptions│   │ • AddClient   │    │ • Telegram    │
│ • Invites      │   │ • GetTraffic  │    │ • Sentry      │
│ • TrialReqs    │   │ • Delete      │    │ • Heartbeat   │
│ • Indexes      │   │ • RetryWithBk │    │   endpoint    │
└───────────────┘    └───────────────┘    └───────────────┘
```

### Data Flow: Subscription Creation

```
User clicks "Get subscription"
        │
        ▼
Telegram Update → main.go event loop (semaphore acquire)
        │
        ▼
Handler.HandleUpdate → HandleCallback ("create_subscription")
        │
        ▼
1. Check inProgressSyncMap (prevent double-click)
2. Check cache (SubscriptionCache.Get)
        │
        ├─ Cache hit → return cached sub
        │
        └─ Cache miss → proceed
        │
        ▼
SubscriptionService.Create(ctx, telegramID)
        │
        ├─ Generate UUID, SubID (5 random bytes → 10 hex chars)
        ├─ Build subscription URL: GLOBAL_SUB_URL + SubID
        │
        ▼
ensureSubscriptionNodes(ctx, sub)
        │
        ├─ Load active nodes for plan (GetNodesByPlanID)
        ├─ Create pending_add records in subscription_nodes
        ├─ Best-effort SyncSubscription (async, errors don't rollback)
        │
        ▼
Database: CreateSubscription (transaction)
        │
        ├─ Revoke old active subs for this user (UPDATE status='revoked')
        └─ INSERT new subscription
        │
        ▼
Cache: Set(telegramID, subscription)
        │
        ▼
Notify admin: "New subscription: @username"
        │
        ▼
Send message to user: subscription URL + QR code

Background sync (eventual consistency):
    SyncSubscription → vpn.Client.CreateSubscription per node
    pending_add → active on success, retry on failure

### Data Flow: Trial Activation via Landing Page

```
User visits: https://vpn.site/i/ABC123DEF
        │
        ▼
GET /i/{code} Handler
        │
        ├─ Validate invite code (regex + DB lookup)
        ├─ Check cookie "rs8kvn_trial_{code}" (already used?)
        ├─ Rate limit: CountTrialRequestsByIPLastHour() < TRIAL_RATE_LIMIT
        │
        ▼ (passed)
CreateTrialSubscription(ctx, inviteCode)
        │
        ├─ XUI: AddClientWithID
        │   • Email: "trial_{subID}"
        │   • Traffic: 1 GB (hardcoded)
        │   • Expiry: now + TRIAL_DURATION_HOURS
        │
        ▼
       Database: CreateTrialSubscription (отрицательный telegram_id до активации)
        │
        ▼
Set cookie: rs8kvn_trial_{code} = {subID}; HttpOnly; Secure; SameSite=Strict
        │
        ▼
Render trial.html with:
  • HappLink: "happ://add/{subscriptionURL}"
  • SubURL (copyable)
  • TelegramLink: "tg://resolve?domain=bot_username?start=trial_{subID}"
        │
        ▼
User clicks "Добавить в Happ" → opens Happ app with subscription
User clicks "Активировать" → opens Telegram bot, binds trial to account
```

### Subscription Proxy Flow

```
User opens subscription link in client
        │
        ▼
GET /sub/{subID}
        │
        ├─ Validate subID format (regex: ^[a-zA-Z0-9_-]+$)
        ├─ Check cache (TTL 240s)
        │
        ├─ Cache hit? → verify subscription active in DB → serve cached
        └─ Cache miss → proceed
        │
        ▼
GetWithPlanAndNodes(subID) — load subscription + plan + active nodes
        │
        ▼
For each active node:
  ├─ Build sourceURL:
  │   • 3x-ui/proxman: subscription_url + "/" + subID
  │   • fetch: subscription_url as-is
  ├─ FetchFromNode(ctx, sourceURL) — HTTP GET
  ├─ DetectFormat (JSON / Clash / Base64 / Plain)
  └─ Aggregate subscription-userinfo headers
        │
        ▼
Merge all sources:
  • JSON/Clash configs and decoded share links → normalised serverConfig list
  • Skip protocols Xray cannot express (e.g. TUIC)
  • Aggregate upload/download/expire across nodes
        │
        ▼
ConvertJSONConfigsToXray + tagProxyOutbounds
        │
        ▼
Render one complete Xray-core client config per node
(template: templates/xray_client.json, remarks = node name)
        │
        ▼
Cache.Set(240s) → return a JSON ARRAY of configs with
Content-Type: application/json; charset=utf-8 + Subscription-Userinfo
```

The response body is a JSON **array** of complete Xray-core configs (XTLS Subscription
Standards shape), one element per node, not share links and not base64. This matters:
v2rayNG imports one profile per array element and, from a single config, keeps only the
first outbound — a single-object response would show the user one node out of N.

## Stack

| Component | Library/DB | Version |
|-----------|------------|---------|
| Go | `go` | 1.27+ |
| Telegram API | `go-telegram-bot-api/telegram-bot-api/v5` | v5.5.1 |
| ORM | `gorm.io/gorm` + `gorm.io/driver/sqlite` | v1.31.2 |
| DB engine | SQLite (mattn/go-sqlite3, CGO) | `./data/rs8kvn.db` |
| Migrations | `golang-migrate/migrate/v4` | v4.20.1 |
| QR Code | `piglig/go-qr` | v1.1.0 |
| Logging | `go.uber.org/zap` + `lumberjack.v2` | v2.2.1 |
| Error tracking | `getsentry/sentry-go` | v0.50.0 |
| Metrics | `prometheus/client_golang` | v1.25.0 |
| Concurrency | stdlib `sync` — custom `flightGroup` (singleflight), keyed mutexes; `go.uber.org/goleak` v1.3.0 (tests) | — |
| Testing | `stretchr/testify` | v1.12.1 |
| CI/CD | GitHub Actions → golangci-lint, gosec, test, Docker → GHCR | — |

## Current State

### Working Features

**User Features:**
- `/start`, `/help`, `/mysub` — start commands with inline keyboards (`/mysub` opens the subscription window directly)
- 📋 Subscription view — traffic usage, subscription link, QR code
- ☕ Donate, ❓ Help — auxiliary menus
- 🔗 Referral system — share links with in-memory cache + periodic DB sync
- 🎁 Trial subscriptions via `/i/{code}` landing page with Happ deep-links


**Admin Features:**
- `/del <id>` — delete subscription by ID
- `/setplan <subscription_id> <plan_id> [days]` — change subscription plan through the service layer (subscription row + node reconciliation + best-effort VPN sync; free plan clears expiry, future expiry preserved when `days` omitted, else 30-day default)
- `/v` — version info (admin only)
- **Web admin panel** (`/admin/`, `package admin` + Svelte SPA `admin/`): plans/products/nodes CRUD, subscriptions (plan/revoke/reset-traffic/sync), orders & revenue, broadcasts, audit log, sync queue, trials. Enabled by `ADMIN_TOKEN` (empty = panel not started); contracts in `doc/adr/0002-admin-panel-contract.md` and `doc/specs/admin/00-common.md`…`11-trials.md`; dev harness: `make admin-serve`
**Broadcast management (admin panel, not Telegram commands):** ботовских команд `/broadcast`/`/broadcasts` нет — рассылки управляются в админ-панели (`/admin/`, см. `doc/broadcast.md`). Асинхронный flow: name → draft → **filter selection** → **recipient count preview** → inline confirm. Confirmation queues a campaign; a durable worker snapshots the audience into `broadcasts.recipients_state`, sends in batches (100, concurrency 10), retries transient errors twice, recovers stale leases after restart, and stores final counters/report in `broadcasts`. The confirm step offers **send now** or **schedule** (day picker → hour picker, Moscow time). A scheduled campaign keeps `planned_at` (persisted, never overwritten) and stays `scheduled`; `GetRunnableBroadcasts` only returns it once `planned_at` is due, so it also survives restarts and can be canceled before launch. Recent campaign history with details, cancellation of active campaigns, and retry of failed recipients — тоже в панели. Anonymous trials are excluded; `expired` is not offered as a broadcast status, while `all` is explicit. Migration 036 creates `broadcasts` with recipient state, delivery classification, and retry metadata columns; no recipient table is created. `blocked` means Telegram explicitly reports that the user blocked the bot; deactivated or missing chats are `unreachable`. Details send one compact admin message, while complete ID lists remain in the persisted campaign report.

#### Broadcast Filters

After entering the draft text, the admin sees an inline keyboard for selecting recipient filters. Filters are stored as JSON in `broadcasts.filters` and applied server-side via SQL WHERE clauses.

**Filter fields (`BroadcastFilter` struct):**

| Field | JSON key | Type | Description |
|-------|----------|------|-------------|
| `PlanType` | `plan_type` | `string` | `"paid"` (has `product_id` or positive `price_paid_cents`) or `"free"` (free plan without product and payment). Payment state, not plan name. Empty = all eligible plans. Trials are always excluded. |
| `SubscriptionStatus` | `subscription_status` | `string` | `"active"`, `"revoked"`, `"all"`. Empty = `"active"` (default); expired is not a broadcast option. |
| `RegisteredAfter` | `registered_after` | `*time.Time` | Users registered after this date (inclusive). |
| `RegisteredBefore` | `registered_before` | `*time.Time` | Users registered before this date (inclusive). |
| `InactiveDays` | `inactive_days` | `*int` | `0` = never accessed (`last_request IS NULL`). `>0` = last access older than N days. `nil` = no filter. |
| `EverPaid` | `ever_paid` | `*bool` | `true` = at least one paid order in `orders` table. `false` = never paid. `nil` = no filter. |

**How filters combine:**

All active filters are combined with **AND** logic. Example:
```json
{"plan_type": "paid", "inactive_days": 30, "ever_paid": true}
```
= Paid plan AND inactive for 30+ days AND has payment history.

**Keyboard layout (filter selection):**

```
[👥 Все] [💰 Платные] [🆓 Бесплатные]
[📋 Все] [✅ Активные] [🚫 Отозванные]
[📅 Рег. за 3 мес] [📅 Рег. за 6 мес] [📅 Рег. за год] [📅 Рег. все]
[🚫 Не обращались] [⏰ > 1 мес] [⏰ > 3 мес] [👤 Без фильтра]
[💳 Платили] [🆓 Не платили] [👤 Без фильтра]
[✅ Отправить] [❌ Отмена]
```

**Recipient count preview:**

After pressing "✅ Отправить", the system queries `GetFilteredTelegramIDCount` and shows:

```
📦 Рассылка: Промо

👥 Получателей: 1234
🔍 Фильтр: Платные · Активные · Не активны > 30 дн.

⚡ Отправить 1234 пользователям?
```

Buttons:
```
[✅ Подтвердить]
[🔙 Назад к фильтрам] [❌ Отмена]
```

The admin can go back to adjust filters or confirm to start the broadcast.

**SQL WHERE clauses generated:**

| Filter | SQL condition |
|--------|---------------|
| `plan_type: paid` | `product_id IS NOT NULL OR price_paid_cents > 0` |
| `plan_type: free` | `plan_id = (SELECT id FROM plans WHERE name = 'free') AND product_id IS NULL AND price_paid_cents <= 0` |
| `subscription_status: active` | `status = 'active'` |
| `subscription_status: revoked` | `status = 'revoked'` |
| `registered_after` | `created_at >= ?` |
| `registered_before` | `created_at <= ?` |
| `inactive_days: 0` | `last_request IS NULL` |
| `inactive_days: N` | `last_request < datetime('now', '-N days')` |
| `ever_paid: true` | `id IN (SELECT subscription_id FROM orders WHERE status = 'paid')` |
| `ever_paid: false` | `id NOT IN (SELECT subscription_id FROM orders WHERE status = 'paid')` |

**Important notes:**
- `PricePaidCents` is NOT cumulative — it stores the current product price, not total spent. For historical payment checks, the `orders` table is used.
- `plan_type: paid` uses payment fields (`product_id`/`price_paid_cents`), so trial and manually granted premium plans are not treated as paid. Trials are excluded by `telegram_id > 0` and the trial-plan predicate.
- Empty filter `{}` = all active users (same as no filter).
- Broadcast details show counters plus complete Telegram ID lists for delivered, blocked, failed, and unprocessed recipients; blocked IDs are retained in `delivery_report.blocked`.
- Filters are applied at the SQL level (not in-memory), so they scale to thousands of users.
- `/send <id|username> <msg>` — private message (rate limit: 1 per minute per admin)
- `/refstats` — referral statistics (top 10 from cache)
- 📊 Stats — bot statistics

| **Infrastructure** |
| - 3x-ui integration — Bearer token auth (no session/login/CSRF), client CRUD, RetryWithBackoff (up to 3 attempts = 2 retries, jitter), flow detection
| - Multi-node subscription synchronization — `subscription_nodes` table with 4-state sync machine (active/pending_add/pending_remove/pending_update), per-subscription locking, retry with exponential backoff |
| - Health endpoints — `/healthz` (503 when Down), `/readyz` (503 during init)
| - Invite/trial landing — `/i/{code}` with IP rate limit (3/hour), cookie dedup (TRIAL_DURATION_HOURS, default 3h) |
| - Per-user rate limiting — chatID token bucket (30 tokens, 5/sec refill, 10-min idle cleanup) |
| - Subscription proxy — `GET /sub/{subID}` with multi-node aggregation, headers, 240s TTL cache, in-process singleflight per subID (`flightGroup`) |
| - Daily backups — WAL checkpoint, atomic copy, 30 rotated backups by default |
| - Sentry error tracking (+ traces), Zap structured JSON logging with rotation
| - Order/Product tracking — payment lifecycle (pending/paid/expired/canceled) with 30-min payment window
| - Docker: multi-stage build (UPX compression), non-root user, healthcheck, GHCR images
| - CI/CD: GitHub Actions — golangci-lint, gosec, tests (race), Docker build/push
| - Prometheus metrics — `/metrics` endpoint with HTTP, bot, XUI, DB, cache, subscription, and payment metrics |
| - VPN client abstraction — `internal/vpn/` package with `Client` interface, `NewClient` factory routing by node type (3x-ui, proxman, fetch) |
| - Plans & pricing — `plans`, `products`, `orders` tables for subscription plan management and payment lifecycle |
| - Orphan reconciliation — initial pass after 30s, then every 8h; orphaned subscriptions are revoked rather than deleted |
| - Subscription expire worker — background worker handling subscription expiration |

### Test Coverage

Measured 2026-11-06 with `go test ./... -count=1 -coverprofile` (21 packages, exit 0).
`✅ ≥ 80%`, `🟡 60–80%`, `🔴 < 60%`.

| Module | Coverage | Status |
|--------|----------|--------|
| `internal/ratelimiter` | **92.6%** | ✅ |
| `internal/xui` | **91.2%** | ✅ |
| `internal/config` | **89.8%** | ✅ |
| `internal/web` | **89.3%** | ✅ |
| `internal/utils` | **86.1%** | ✅ |
| `internal/flag` | **84.5%** | ✅ |
| `internal/vpn` | **83.5%** | ✅ |
| `internal/heartbeat` | **83.3%** | ✅ |
| `internal/subserver` | **80.4%** | ✅ |
| `internal/service` | **80.1%** | ✅ |
| `internal/backup` | **79.9%** | 🟡 |
| `admin` (Go side of the panel) | **78.9%** | 🟡 |
| `internal/scheduler` | **77.7%** | 🟡 |
| `internal/metrics` | **77.1%** | 🟡 |
| `internal/service/payment/platega` | **76.0%** | 🟡 |
| `internal/database` | **74.2%** | 🟡 |
| `internal/bot` | **69.4%** | 🟡 |
| `internal/logger` | **60.5%** | 🟡 |
| `cmd/bot` | **16.4%** | 🔴 (covered indirectly by e2e) |
| **Overall** | **70.8%** | 🟡 |

`internal/testutil` and `tools/adminserve` ship without their own tests (0%).

All tests pass with `-race` detector. Fuzzing enabled for critical functions.

---

## Critical Nuances

### 3x-ui Integration
- **API Token auth:** Bearer token via `Authorization` header (no session/login/CSRF/cookiejar)
- **Node configuration:** Managed entirely via the `nodes` DB table (host, API token, inbound IDs, type, subscription URL). Multi-node support via `nodes` table.
- **VPN client abstraction:** `internal/vpn/` package provides `Client` interface with `NewClient` factory routing by `NodeType` (3x-ui, proxman, fetch). Each node gets its own VPN client instance. Fetch nodes use no-op client — subscription_url fetched directly by subserver.
- **RetryWithBackoff:** up to 3 total attempts (2 retries) with exponential backoff + jitter. DNS errors fast-fail.
- **Subscription defaults:** новый клиент создаётся на каноническом free-плане с `ExpiresAt = NULL` (`service/subscription.go` Create); в профиль панели уходит `reset: 30` (`config.SubscriptionResetDay`, дней от создания)
- **Auto-reset:** Only works when `expiresAt` > 0. Traffic resets every 30 days, expiry extends (3x-ui auto-renew logic)
- **Client email:** `trial_{subID}` for trial, `{username}` for regular
- **Flow detection:** When creating/updating clients, fetches inbound config via `GET /panel/api/inbounds/get/{id}` to determine transport type. Flow is set based on transport: `tcp` → `"xtls-rprx-vision"`, `xhttp/h2/ws/grpc` → `""` (empty). A failed inbound read fails the call (no guessed flow): a wrong value would silently mis-provision the client. v3.11 additionally strips flow itself for inbounds that cannot use it, and the update call is scoped to its own flow group via `?inboundIds=` (`doc/architecture.md`, «Контракт API панели 3x-ui» §4.5, §4.8).
- **Multi-inbound:** Nodes store `inbound_ids` as a JSON array. Client creation sends all inbounds of one flow group per panel call (`{client, inboundIds}`).

### Subscription Flow
- **Trial:** `/i/{code}` → IP rate limit (3/hour) → DB trial record (negative telegram_id) → user clicks link in Telegram → `BindTrialSubscription` sets telegram_id (из отрицательного в реальный), sets referred_by if from invite
- **Regular:** `create_subscription` callback → VPN client provisioning (per-node) → `subscription_nodes` records created as `pending_add` → DB record → cache invalidate → admin notify
- **Sync pipeline:** Background `SyncPendingNodes` worker processes `pending_add`/`pending_remove`/`pending_update` states with per-subscription locking and exponential backoff retry
- **Trial cookie:** `rs8kvn_trial_{code}` prevents duplication for the trial duration (`TRIAL_DURATION_HOURS`, по умолчанию 3 ч; HttpOnly, Secure, SameSite=Strict)
- **Atomic cleanup:** `DELETE ... RETURNING` for expired trials (prevent race with bind)
- **Share referral:** `pendingInvites[chatID]` cached 60 min (in-memory, periodic cleanup prevents leak)
- **TelegramID conventions:** Positive = bound users, Negative = unbound trial subscriptions

### Payments (Platega)
- **Entry point:** `POST /payment/callback` — guard chain 405/503/401/400/200; body 256 KiB, `UseNumber`, single JSON document.
- **Confirm:** `CONFIRMED` → `OrderService.ConfirmPayment` — atomic CAS `pending → paid` + subscription update + plan reconciliation in one DB transaction (`ConfirmOrderPaidCAS` with `ApplyPlanInTxFn`). Post-commit `SyncSubscription` is best-effort (≤20 s timeout, background worker retries).
- **Admin alerts (best-effort Markdown, `TelegramAdminID`):** on activation (`Activated=true`, only the pending→paid caller) `notifyAdminPaid` — tariff, formatted amount, clickable buyer link (`utils.FormatUserLink`), `🆕 Покупка` vs `🔄 Продление` (from `PricePaidCents`/`ProductID` captured before CAS); on paid-order chargeback (`WasPaid=true`) `notifyAdminChargeback` — single alert with tariff, amount, buyer link and access status (downgraded to free / preserved). Every integration problem (mismatch, late/unknown callback, provider error, DB failure) → `NotifyPaymentIssue` → `notifyAdmin` + `payment_issues_total{event}`. Duplicate callbacks are silent.
- **Late confirmed payment:** `CONFIRMED` for an `expired`/`canceled` order never activates it — money flagged for manual review (refund or manual activation), admin alerted (`late_confirmed_callback`). Race documented in `doc/platega-T3.md` §5.4.
- **Chargeback:** `CHARGEBACKED` on a paid order auto-downgrades the subscription to the free plan unless another paid order exists (access preserved for manual review).
- **Payment window:** link lifetime is determined by Platega `expiresIn` and stored as absolute UTC `payment_expires_at`; a still-valid saved link is reused. Only a new `RequestPayment` after that timestamp terminalizes the pending order as `expired`; a late `CONFIRMED` for an `expired`/`canceled` order never activates it and is sent for manual review.
- **Metrics:** `payment_operations_total{operation,result}`, `payment_operation_duration_seconds`, `payment_amount_cents_total{operation,currency}` (confirmed/chargeback), `payment_issues_total{event}`.

### Subscription Deletion
- **Order:** Mark as revoked → best-effort deprovision VPN access → physical deletion of DB row
- **Rationale:** Subscription is immediately inaccessible after revoked status is set. VPN deprovisioning is best-effort (background sync retries on failure). Physical deletion happens last. See AGENTS.md for detailed flow description.
- **Referral cache:** `DecrementReferralCount` called after successful deletion.

### Subscription Proxy
- **Endpoint:** `GET /sub/{subID}` — subID = SubscriptionID from DB (5 random bytes → 10 hex chars)
- **Config:** Subserver агрегирует ответы активных нод как-is; отдельный extra-servers файл не используется.
- **Cache:** 240s TTL hardcoded (`config.SubServerCacheTTL`)
- **Singleflight:** First request fetches, others wait and get same result (prevents thundering herd) — загрузка внешнего конфиг-файла не выполняется (фича удалена)
- **Content-Length:** Removed after merge (body size changes, Go uses chunked encoding)
- **Rate limiting:** Currently none — 240s cache TTL mitigates abuse; future: per-IP limit

### Referral Cache
- **Source of truth:** subscriptions table (`SELECT referred_by, COUNT(*) GROUP BY referred_by`)
- **Cache purpose:** Read-through for real-time display (`/refstats`) without hitting DB
- **Save() is no-op:** DB already reflects correct count after changes (Created/Deleted/Bound)
- **Sync():** Calls `Load()` hourly to refresh from DB
- **Admin rate limit:** `/send` — 1 сообщение в минуту на админа (token bucket: 1 token, refill 1/60 в секунду, `internal/bot/handler.go:612`)

### Database
- **Engine:** SQLite (mattn/go-sqlite3, WAL mode)
- **Soft deletes:** Отсутствуют — при удалении подписка сначала помечается `status='revoked'`, затем выполняется best-effort депровизионирование VPN-доступа, и только потом происходит физическое удаление строки из БД (см. AGENTS.md: Delete flow).
- **Trial subscriptions:** `telegram_id < 0` (negative value) until activated via `/start trial_{subID}`
- **Migrations:** Auto-applied on startup from `internal/database/migrations/` (embedded via `go:embed`)
- **Legacy support:** Auto-migration for pre-embedded databases (adds `subscription_id` column, drops `x_ui_host`)
- **trial_requests cleanup:** 1-hour cutoff (matching rate-limit window) + 1s buffer to avoid boundary race
- **Connection pool:** `MaxOpenConns=4`, `MaxIdleConnsDB=4`; SQLite uses WAL with `_busy_timeout=5000` and `_foreign_keys=on` per connection. WAL permits concurrent readers but SQLite still serializes writers; DB pool wait metrics are cumulative `sql.DBStats`, not queue length.
- **Orders:** `orders` table tracks payment lifecycle: pending → paid → expired/canceled. Statuses enforced via CHECK constraint (created with the table, migration 017 — effective, unlike the ALTER-based retry CHECK from 025). Payment window is provider-defined by Platega `expiresIn` and stored as absolute `payment_expires_at`; a new `RequestPayment` after that timestamp terminalizes the pending order as `expired`, while a late `CONFIRMED` for an `expired`/`canceled` order never activates it and is handled as manual review.
- **Nodes:** `nodes` table stores VPN panel sources (host, api_token, inbound_ids, type, subscription_url). Managed via DB only.
- **Plans:** `plans` table (name, devices_limit, traffic_limit), `plan_nodes` M2M join, `products` (duration, price), `subscription_nodes` (sync state machine: active/pending_add/pending_remove/pending_update)
- **Devices tracking:** `subscriptions.devices` column stores JSON array of client request header maps (HWID, Device-OS, etc.). `ips` column stores IP→timestamp entries. `last_request` column (*time, indexed) records the last time a client fetched its subscription via `/sub/{id}` (best-effort, updated on both cache hit and cache miss).

### Configuration
- **Required:** `TELEGRAM_BOT_TOKEN`, `TELEGRAM_ADMIN_ID` (must be positive), `GLOBAL_SUB_URL` (required, builds sub URLs)
- **Validated:**
  - `GLOBAL_SUB_URL` — must be valid URL with http/https scheme (S3: scheme allowlist)
  - `SENTRY_DSN`, `HEARTBEAT_URL` — must be valid URLs with http/https scheme
  - `SITE_URL` — must be valid URL
- **Web server:** Runs on `WEB_SERVER_PORT` (default 8880), bound to all interfaces
- **Init failure:** Fatal exit for DB, XUI, and Bot API init errors (cannot operate without them)
- **SUBSERVER_ACCESS_LOG:** Optional path for `/sub/{id}` access logging (space-separated format with upstream fetch stats)

### Rate Limiting
- **Per-user (Telegram):** Each `chatID` gets own token bucket (max 30 tokens, refill 5/sec)
  - Applied to all command/callback handlers
  - `MaxConcurrentHandlers=10` semaphore prevents goroutine explosion
- **Trial endpoint (IP-based):** 3 requests/hour per IP (DB-tracked, auto-cleanup)
- **Admin `/send`:** 1 сообщение в минуту на админа (in-memory token bucket per admin, 1 token / 1/60 refill)
- **Broadcast:** параллельные goroutine-отправки (concurrency 10, без per-message throttle); Telegram 429 обрабатывается по `retry_after` (до 5 ожиданий на сообщение), повторы доставки — linear backoff 300 мс × attempt

### Security
- **Input validation:** Regex validation rejects path-separator/invalid characters in invite codes (`internal/web/web.go`) and subscription IDs.
- **IP spoofing (S2):** `getClientIP` uses rightmost IP from `X-Forwarded-For` (set by trusted reverse proxy), NOT leftmost (client-controlled, spoofable). Only trusted from loopback.
- **URL scheme restriction (S3):** `validateURL` restricts all configured URLs to `http`/`https` schemes only — prevents `file://`, `gopher://`, etc. SSRF vectors
- **Web→bot dependency break (A1):** `internal/web` no longer imports `internal/bot` — `Server.botUsername string` instead of `*bot.BotConfig`, reducing coupling and attack surface
- **API auth:** Timing-safe token comparison via `crypto/subtle.ConstantTimeCompare`
- **No secrets in code:** `.env` only, `.env.example` has placeholders
- **HTTP timeouts:** ReadHeaderTimeout 5s, ReadTimeout 10s, WriteTimeout 30s, IdleTimeout 60s
- **Port binding:** Verified before goroutine launch — `net.Listen()` then `Serve()` in separate goroutine
- **Non-root Docker:** UID 1000, `no-new-privileges:true`
- **RetryWithBackoff:** up to 3 total attempts (2 retries) with exponential backoff + jitter; DNS errors fast-fail


### Health Checks
- **`/healthz`:** DB ping → 200 (ok) or 503 (down)
- **`/readyz`:** Simple flag — set to true only after all services initialized → 200 or 503

### Docker
- **Base:** Alpine 3.24 (runtime, with procps), golang:1.27-alpine (builder)
- **Binary:** UPX compressed (-9) — ~30–40% smaller
- **Migrations:** Embedded via `COPY internal/database/migrations`
- **Data volume:** `./data:/app/data` (persistent)
- **Health check:** `wget -q -O - http://127.0.0.1:8880/healthz` (application and database health)
- **Resource limits:** 0.5 CPU, 128MB memory (2× GOMEMLIMIT for GC headroom)
- **Stop grace period:** 90s, SIGTERM

---

## Quick Commands

```bash
# Run all tests with race detector
go test -race -count=1 ./...

# Run with coverage
go test -coverprofile=coverage.out ./...
go tool cover -func=coverage.out

# Build binary
go build -ldflags="-s -w -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo unknown) -X main.buildTime=$(date -u +'%Y-%m-%dT%H:%M:%SZ')" -o rs8kvn_bot ./cmd/bot

# Run linters
golangci-lint run ./...
gosec ./...

# Run locally
go run ./cmd/bot
```
