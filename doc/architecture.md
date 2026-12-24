# Архитектура — rs8kvn_bot

## Карта документации

Документ без строки в этой таблице считается неактуальным. Новый документ
добавляется сюда же — иначе он просто ляжет и умрёт. Источник истины по
взаимодействию с панелью — раздел «Контракт API панели 3x-ui» в конце этого
документа + contract-тесты `internal/xui/client_test.go`.

| Документ | О чём | Когда читать |
|---|---|---|
| `architecture.md` | устройство системы, модули, потоки | перед изменением архитектуры |
| `operations.md` | эксплуатация: деплой, логи, health, инциденты | при инциденте или релизе |
| `installation.md` | развёртывание с нуля | при первичной установке |
| `api.md` | HTTP-эндпоинты бота и веба | при работе с API |
| `audit-log.md` | модель аудита и правила событий | при изменении `internal/database/audit_log.go` |
| `security.md` | требования безопасности | перед изменением auth/секретов |
| `broadcast.md` | рассылки: панель, воркер доставки, состояние получателей, деактивация заблокировавших | при работе с broadcast-флоу |
| `monitoring.md` | Better Stack: дашборды, алерты, метрики приложения, шаблоны запросов | при работе с метриками и дашбордами |
| `doc/specs/admin/` | ТЗ на экраны админ-панели + общий контракт (`00-common.md`) | при изменении панели |
| `doc/adr/` | принятые архитектурные решения | **до** предложения рефакторинга: не переоткрывать |
| `CONTEXT.md` (корень) | глоссарий домена: сущности, потоки, инфраструктурные понятия | при проектировании и обзорах архитектуры |
| `doc/archive/` | исторические документы: ТЗ Platega, план Stars, спека синхронизации, аудит панели | только по прямой необходимости, не как источник истины |
| `reports/`, `diagrams/` | недельные маркетинговые посты и интерактивные визуализации | только по прямой необходимости, не как источник истины |

По правилам `AGENTS.md` не читать и не писать: `bypass_clients_comparison.md`,
`bypass_research.md`, `marketing_strategy.md`, `nginx-xhttp-hysteria2-architecture.md`,
`task-bot-integration.md`.

## Стек

| Компонент | Библиотека/БД | Версия |
|-----------|---------------|--------|
| Go | `go` | 1.27.4 |
| Telegram API | `go-telegram-bot-api/telegram-bot-api/v5` | v5.5.1 |
| ORM | `gorm.io/gorm` + `gorm.io/driver/sqlite` | v1.31.2 / v1.6.0 |
| Движок БД | SQLite (mattn/go-sqlite3, CGO) | `./data/rs8kvn.db` |
| Миграции | `golang-migrate/migrate/v4` | v4.20.1 |
| QR-коды | `piglig/go-qr` | v1.1.0 |
| Логирование | `go.uber.org/zap` + `lumberjack.v2` | v1.28.0 / v2.2.1 |
| Отслеживание ошибок | `getsentry/sentry-go` | v0.50.0 |
| Метрики | `prometheus/client_golang` | v1.25.0 |
| Конкурентность | stdlib `sync` — собственные `flightGroup` (singleflight) и keyed-mutex; `go.uber.org/goleak` (тесты) | v1.3.0 |
| Тесты | `stretchr/testify` | v1.12.1 |
| CI/CD | GitHub Actions → golangci-lint, gosec, тесты, Docker → GHCR | — |

## Несколько outbounds на ноде

Одна 3x-ui-нода теперь может выставлять несколько инбаундов. ID инбаундов
хранятся JSON-массивом в `nodes.inbound_ids` и передаются панели как
`inboundIds` при создании/обновлении клиента.

rs8kvn_bot — production-ready Telegram-бот для раздачи подписок
VLESS+Reality+Vision через панели 3x-ui и proxman. Написан на Go по принципам чистой архитектуры.

**Ключевые характеристики:**
- Event-driven с ограниченной конкурентностью (worker pool, семафор)
- Retry с экспоненциальным backoff для внешних зависимостей
- Развитое кеширование (in-memory LRU, TTL)
- Graceful shutdown со скоординированной зачисткой
- 70.8% суммарного покрытия тестами в последнем зафиксированном прогоне (unit, e2e, fuzz, leak detection)
- Трекинг платежей/заказов при покупке подписки
- Синхронизация подписки с нодами через 4-статусную машину (`subscription_nodes`)
- Напоминания об истечении в 3 касания (3д/1д/3ч) с атомарным claim и битмаской (`subscriptions.reminders_sent`)
- Трафик-уведомления на тарифах с лимитом (90%/исчерпан с Premium-CTA, реактивация после сброса) с атомарным claim и битмаской (`subscriptions.traffic_reminders_sent`)
- Динамическое разрешение плана по имени (без хардкода ID)

---

## Контекстная диаграмма системы

```
┌─────────────────────────────────────────────────────────────────────┐
│                         EXTERNAL SYSTEMS                            │
├─────────────────────────────────────────────────────────────────────┤
│  Telegram Bot API       3x-ui Panel         proxman Panel      Optional Monitoring    │
│  (users interact)       (VPN backend)       (VPN backend)       (Sentry, Heartbeat)    │
│         │                     │                     │               │
│         │  GET updates        │  HTTP API           │  POST /ping   │
│         │◄────────────────────┼────────────────────►│              │
│         │                     │                     │               │
└─────────┴─────────────────────┴─────────────────────┴───────────────┘
                                 │
                                 ▼
┌─────────────────────────────────────────────────────────────────────┐
│                         rs8kvn_bot (single binary)                   │
├─────────────────────────────────────────────────────────────────────┤
│                                                                       │
│  ┌─────────────────────────────────────────────────────────────────┐ │
│  │ main.go — Event Loop & Orchestration                           │ │
│  │ • Signal handling (SIGINT, SIGTERM, SIGQUIT)                   │ │
│  │ • Update semaphore (10 concurrent handlers max)                 │ │
│  │ • Background workers startup (backup, heartbeat, trial cleanup, subscription reminders) │ │
│  │ • Web server run in goroutine                                   │ │
│  │ • Graceful shutdown: stop receiving, drain updates, wait WG     │ │
│  └─────────────────────────────────┬───────────────────────────────┘ │
│                                    │                                   │
│       ┌────────────────────────────┼────────────────────────────┐   │
│       ▼                            ▼                            ▼   │
│  ┌──────────┐              ┌──────────────┐              ┌──────────┐│
│  │ Bot API  │              │  Web Server  │              │ Subserver││
│  │ Layer    │              │  (port 8880) │              │ Service  ││
│  │          │              │              │              │          ││
│  │ Handler  │              │ /healthz     │              │ cache    ││
│  │ Commands │              │ /readyz      │              │ merge    ││
│  │ Callbacks│              │ /i/{code}    │              │ headers  ││
│  │ RateLim  │              │ /sub/{subID} │              │          ││
│  │  Cache    │              │ /payment/cb │              │          ││
│  │          │              │ /static/logo│              │          ││
│  │          │              │ /metrics     │              │          ││
│  └────┬─────┘              └──────┬───────┘              └────┬─────┘│
│       │                          │                           │      │
│       │    ┌─────────────────────┼─────────────────────┐     │      │
│       │    │                     │                     │     │      │
│       ▼    ▼                     ▼                     ▼     ▼      │
│  ┌─────────────────────────────────────────────────────────────────┐ │
│  │           Service Layer (Business Logic)                        │ │
│  │  ┌──────────────────┐              ┌─────────────────────────┐ │ │
│  │  │SubscriptionService│              │    ReferralCache        │ │ │
│  │  │ • Create         │              │ • In-memory counts      │ │ │
│  │  │ • Delete         │              │ • Hourly DB sync        │ │ │
│  │  │ • GetWithTraffic │              │ • Increment/Decrement   │ │ │
│  │  │ • CreateTrial    │              └─────────────────────────┘ │ │
│  │  └────────┬─────────┘                                         │ │
│  │           │                                                    │ │
│  │  ┌────────▼─────────┐              ┌─────────────────────────┐ │ │
│  │  │  SyncService     │              │      VPN Clients        │ │ │
│  │  │ • Reconcile      │              │  • 3x-ui (ThreeXUI)     │ │ │
│  │  │ • SyncPending    │              │  • proxman (Proxman)    │ │ │
│  │  │ • process*       │              │  • fetch (FetchClient)  │ │ │
│  │  └────────┬─────────┘              └─────────────┬───────────┘ │ │
│  │           │                                      │               │ │
│  │  ┌────────▼─────────┐                         ┌─┴─────────────┐ │ │
│  │  │  XUIClient       │ (3x-ui API wrapper)     │  Database     │ │ │
│  │  │ • AddClient      │ • Retry+Jitter          │  Service      │ │ │
│  │  │ • GetTraffic     │ • Retry+Jitter          │  (GORM+SQLite)│ │ │
│  │  │ • DeleteClient   │ • Singleflight          │  • CRUD       │ │ │
│  │  │ • Bearer auth  │ • Retry + timeout       │  • Queries    │ │ │
│  │  └──────────────────┘                         └───────────────┘ │ │
│  └─────────────────────────────────────────────────────────────────┘ │
│                                 │                                   │
│                                 ▼                                   │
│  ┌─────────────────────────────────────────────────────────────────┐ │
│  │              Infrastructure & Cross-cutting                     │ │
│  │  ┌──────────────┐  ┌──────────────┐  ┌─────────────────────┐ │ │
│  │  │   Logger     │  │  RateLimiter │  │  SubscriptionSync   │ │ │
│  │  │ (Zap+Sentry) │  │(token bucket)│  │  Worker (pending)   │ │ │
│  │  └──────────────┘  └──────────────┘  └─────────────────────┘ │ │
│  │  ┌──────────────┐  ┌──────────────┐  ┌─────────────────────┐ │ │
│  │  │   Backup     │  │  Heartbeat   │  │   Scheduler         │ │ │
│  │  │ (WAL+rotate) │  │(POST /ping)  │  │(cron: backup, trial)│ │ │
│  │  └──────────────┘  └──────────────┘  └─────────────────────┘ │ │
│  └─────────────────────────────────────────────────────────────────┘ │
│                                                                       │
└───────────────────────────────────────────────────────────────────────┘
                                 │
                                 ▼
                   ┌─────────────────────────┐
                   │  External Resources     │
                   ├─────────────────────────┤
│ • Telegram Bot API      │
│ • 3x-ui Panel (REST)    │
│ • proxman Panel (REST)  │
│ • Sentry (error track)  │
                   │ • Filesystem (data/)    │
                   │ • Network (ports 8880)  │
                   └─────────────────────────┘
```

---

## Структура пакетов

```
admin/              # Admin panel (Svelte SPA + Go API, ADR-0002)
├── server.go       # 51 путь /admin/api/* + /admin/ → SPA (Bearer ADMIN_TOKEN)
├── plans.go, products.go, nodes.go, node_health.go, orders.go, subscriptions.go,
│   broadcasts.go, invites.go, audit.go, overview.go   # хендлеры экранов
├── authlimit.go    # Rate limit неудачных авторизаций (10/min на IP)
├── src/            # Svelte-исходники UI
└── dist/           # Собранный SPA (закоммичен)

cmd/
└── bot/            # main.go, lifecycle.go, supervisor.go — composition root

internal/
├── bot/              # Telegram layer
│   ├── handler.go           # Main router, update loop
│   ├── command.go            # /start, /help, /invite
│   ├── callback.go           # Inline keyboard callbacks
│   ├── admin.go             # /del, /setplan, /send, /refstats
│   ├── broadcast_worker.go  # Delivery worker for panel-scheduled broadcasts (см. broadcast.md)
│   ├── subscription_handler.go # Create/view/QR subscription
│   ├── menu.go              # Navigation: donate, help, back
│   ├── cache.go             # LRU cache (1000 entries, 5min TTL)
│   ├── referral_cache.go    # Referral count cache (sync hourly)
│   ├── keyboard_builder.go  # Telegram inline keyboards
│   └── message_sender.go    # Rate-limited send wrapper
├── web/              # HTTP server (no longer imports internal/bot — A1 fix)
│   ├── web.go               # Server struct, routes, health, getClientIP
│   ├── middleware.go        # Access-log response recording
│   └── templates/           # trial.html, error.html
├── subserver/         # Subscription server (aggregation + Xray JSON rendering)
│   ├── service.go           # Thin cache adapter over SubscriptionCache (Get/Set/Invalidate)
│   ├── fetch.go             # Fetch from upstream nodes + format detection (JSON/Clash/Base64/Plain)
│   ├── xray.go              # serverConfig → Xray-core outbound conversion (VLESS/VMess/Trojan/SS/Hysteria2)
│   ├── subscription_handler_split.go # Handler pipeline; buildResponse renders one full config per node
│   ├── servers.go           # Subscription format helpers and server-config conversion
│   └── templates/xray_client.json # Embedded per-profile client template (remarks, inbounds, dns, routing)
├── service/          # Business logic
│   ├── subscription.go      # Use cases: Create, Delete, DeleteByID, Renew; unified two-phase teardown (revokeAndDeprovisionThenDelete)
│   ├── subscription_reminders.go # Reminder window model and Telegram delivery
│   ├── subscription_traffic.go # Presentation: TrafficInfo, GetWithTraffic
│   ├── sync.go              # Multi-node subscription sync (Reconcile, SyncPendingNodes, реестр NodeClients)
│   ├── plan_reconcile.go     # Single subscription_nodes transition core + db/tx planNodeStore adapters
│   ├── order.go             # Order lifecycle (Create, Activate, Expire)
│   └── subscription_presentation.go # Presentation: TrafficInfo, «🔄 Сброс» card line (describeTrafficReset)
├── vpn/                # VPN client abstraction (multi-node, multi-type)
│   ├── client.go            # Client interface, Config, NewClient factory, idempotent error classification (ErrSubscriptionAlreadyExists / ErrSubscriptionNotFound)
│   ├── threex_ui.go         # 3x-ui specific client implementation (classifies Create/Update/Delete)
│   ├── proxman.go           # proxman client implementation (classifies Create/Delete)
│   └── fetch.go             # fetch client (read-only HTTP, no-op provisioning)
├── xui/              # Legacy 3x-ui API client (used by vpn/threex_ui.go)
│   ├── client.go            # 3x-ui REST API + RetryWithBackoff (Bearer auth, multi-outbound flow grouping; reads client profile via GET /clients/get/{email})
│   ├── classify.go          # Single panel-response classifier: {success,msg,obj} envelope → sentinel errors
│   └── errors.go            # Sentinel errors (ErrClientNotFound, ErrClientAlreadyExists)
├── database/         # Persistence
│   ├── service.go           # GORM service + connection pool
│   ├── migrations.go        # Embedded migration runner
│   ├── migrations/          # Embedded SQL migrations through the current schema version
│   ├── models.go            # Subscription, Plan, Node, Product, Order, Invite, SubscriptionNode
│   ├── trials.go             # Trial subscription logic, generateTrialTelegramID
│   ├── subscriptions.go      # Subscription CRUD and lifecycle queries
│   ├── subscription_reminders.go # Atomic reminder claim/release and expiry query
│   ├── nodes.go             # Node CRUD
│   ├── plans.go             # Plan CRUD
│   ├── products.go          # Product CRUD
│   ├── products_admin.go    # Product CRUD for admin panel (sentinel errors, DTO)
│   ├── orders.go            # Order CRUD
│   ├── broadcasts.go        # Broadcast campaigns, filters, recipient state
│   ├── audit_log.go         # Audit event registry (constants + constructors)
│   ├── audit_log_repo.go    # audit_log repository (append-only INSERT/SELECT)
│   └── subscription_nodes.go # SubscriptionNode CRUD
├── config/           # Configuration
│   ├── config.go            # Load + validate (URL scheme allowlist via S3)
│   └── constants.go         # All defaults & limits
├── flag/             # Typed environment variable registry
│   └── flag.go              # Registry, typed flags (string, int, int64)
├── metrics/          # Prometheus metrics
│   └── metrics.go           # HTTP, bot, XUI, DB, cache metrics
├── logger/           # Logging
│   └── logger.go            # Zap + Sentry + lumberjack
├── ratelimiter/      # Rate limiting
│   ├── ratelimiter.go       # Token bucket core
│   └── per_user.go          # Per-chatID wrapper
├── scheduler/        # Background jobs
│   ├── backup.go            # Daily backup (03:00)
│   ├── trial_cleanup.go     # Expired trial cleanup at startup and every 3h
│   ├── subscription_sync_worker.go  # SyncPendingNodes worker
│   ├── subscription_expire_worker.go # Subscription expiry worker
│   ├── subscription_reminder_worker.go # Expiry reminders: 3d / 1d / 3h, idempotent bitmask
│   └── subscription_traffic_worker.go # Traffic quota notifications: 90%/exhausted/reset, bitmask
├── backup/           # Backup engine
│   └── backup.go            # WAL checkpoint + atomic copy + rotate
├── heartbeat/        # External monitoring
│   └── heartbeat.go         # Periodic POST to HEARTBEAT_URL
├── interfaces/       # DI interfaces
│   └── interfaces.go        # BotAPI, XUIClient; composition-root DatabaseService; per-consumer seams (ADR-0001): SubscriptionStore, SyncStore, OrderStore, BotStore, ReferralCountSource, ReferralInviteStore, AuditLogWriter, WebRepository
├── utils/            # Utilities
│   ├── uuid.go              # Crypto-random UUID v4, SubID, invite code
│   ├── qr.go                # QR code generation
│   ├── retry.go             # Retry helper
│   ├── format.go            # Progress bar, date formatting
│   └── markdown.go          # Markdown sanitization
└── testutil/         # Test helpers
    └── testutil.go          # Config/XUI/Bot fakes + real-SQLite helper + per-consumer fakes
                              # (ServiceStoreFake, BotStoreFake, SubscriptionRepositoryFake,
                              # ReferralCountSourceFake, ReferralInviteStoreFake, AuditLogWriterFake)
```

---

## Разбор компонентов

### 1. Главный цикл событий (cmd/bot/main.go)

**Модель конкурентности:** worker pool, ограниченный семафором.

```go
updateSem := make(chan struct{}, config.MaxConcurrentHandlers) // capacity = 10

for update := range updates {
    select {
    case updateSem <- struct{}{}: // acquire slot (blocks if full)
        updatesWg.Add(1)
        go func(u tgbotapi.Update) {
            defer func() {
                <-updateSem // release
                updatesWg.Done()
            }()
            handleUpdateSafely(ctx, handler, u)
        }(update)
    case <-ctx.Done():
        break eventLoop
    }
}
```

**Зачем семафор?** Предотвращает неограниченное создание goroutine под нагрузкой (Telegram может присылать всплески апдейтов).

**Последовательность graceful shutdown:**
1. Получен сигнал → закрывается `ctx.Done()`
2. `botAPI.StopReceivingUpdates()` — останавливает long polling
3. Канал updates осушается (опустошается)
4. Ожидание `updatesWg` (обработчики в полёте) с таймаутом 90 с
5. Ожидание фоновых воркеров (`wg.Wait()`) с таймаутом 90 с
6. Закрытие логгера, базы данных

**Итог:** апдейты не теряются, все обработчики завершаются или уходят по таймауту, чистый выход.

---

### 2. Клиент XUI (internal/xui/client.go)

**Возможности:**
- Stateless **Bearer-авторизация**: каждый запрос ставит `Authorization: Bearer <apiToken>` (без сессии, cookie jar, login/relogin).
- `doHTTPRequest` выполняет сырой HTTP с потолком размера ответа (`MaxResponseSize`); не-200 → `ErrNon200Response` (без ретрая на серверных ошибках).
- Retry с экспоненциальным backoff + jitter через `utils.RetryWithBackoff` (максимум 3, старт 2 с). Ретраебельность решает `utils.IsRetryable`.
- Multi-outbound aware: группирует `inboundIDs` по требуемому `flow` и делает один вызов панели на flow-группу.

**Request-слой (`doHTTPRequest`):**

```go
req.Header.Set("Authorization", "Bearer "+c.apiToken)
req.Header.Set("Accept", "application/json")
// body present → Content-Type: application/json
resp, err := c.httpClient.Do(req)
// non-200 → ErrNon200Response (not retried)
// body capped at config.MaxResponseSize
```

**Устойчивость:**
- **Retry** — `AddClientWithID` / `UpdateClient` / `DeleteClient` / `GetClientTraffic` оборачивают вызов панели в
  `utils.RetryWithBackoff(ctx, config.XUIMaxRetries, config.XUIInitialRetryDelay, fn)` (3 попытки, база 2 с,
  экспонента ×2 с jitter ±50%). Ретраятся только сетевые ошибки (`IsRetryable`); DNS-ошибки и
  не-200-ответы считаются **неретраебельными**. Отмена контекста прерывает сразу.

**Группировка инбаундов по flow:**
`groupInboundIDsByFlow` запрашивает транспорт каждого инбаунда (`GET /panel/api/inbounds/get/{id}` → `GetRequiredFlow`)
и раскладывает ID инбаундов по flow-группам (например `xtls-rprx-vision` против транспортов без flow). Create использует
обёртку `{client, inboundIds}`; update — плоский объект клиента плюс `?inboundIds=`, чтобы вызов группы затрагивал
только её инбаунды (без фильтра панель переписывает все привязанные инбаунды, и побеждает flow последней группы —
см. «Контракт API панели 3x-ui», раздел 4.5). Один вызов панели на flow-группу.

**Эндпоинты:**
| Операция | Метод + путь |
|----|---------------|
| Добавить | `POST /panel/api/clients/add` |
| Удалить | `POST /panel/api/clients/del/{email}` |
| Обновить | `POST /panel/api/clients/update/{currentEmail}` |
| Трафик | `GET /panel/api/clients/traffic/{email}` |
| Пинг/проверка | `GET /panel/api/server/status` |

---

### 3. Ограничитель частоты (internal/ratelimiter/)

**Token bucket на пользователя:**

```go
type TokenBucket struct {
    tokens     float64
    lastRefill time.Time
    mu         sync.RWMutex
}

// Allow() consumes 1 token if available, refills based on elapsed time.
// Returns true if token taken, false if would block.
```

**Обёртка на пользователя:**

```go
type PerUserRateLimiter struct {
    buckets map[int64]*TokenBucket // chatID → bucket
    mu      sync.RWMutex
    maxTokens  float64 // 30
    refillRate float64 // 5/sec
}
```

**Использование:**
```go
if !rateLimiter.Allow(chatID) {
    // reject command (return silently or send "rate limited")
    return
}
```

**Зачистка:** протухшие бакеты удаляются каждые `CacheTTL*2` (10 мин) по `lastRefill`.

---

### 4. Стратегия кеширования

**Двухуровневое кеширование:**

| Кеш | Назначение | TTL | Размер | Вытеснение |
|-------|---------|-----|----------|----------|
| `SubscriptionCache` (bot/cache.go) | Кеш подписок по `telegramID` | 5 мин | 1000 записей | LRU + периодическая зачистка |
| `ReferralCache` (bot/referral_cache.go) | Счётчики рефералов по referrer | синк каждый час | не ограничен (ограничен числом пользователей) | N/A (полная перезагрузка) |
| `SubserverCache` (subserver/cache.go) | Слитые тела подписок по `subID` | 240 с (4 мин) | 10000 записей | истечение TTL |

**Точки инвалидации кеша:**
- Подписка создана → `invalidateCache(telegramID)`
- Подписка удалена → `invalidateCache(telegramID)`
- Trial привязан → `invalidateCache(telegramID)`
- Перезагрузка subserver → весь кеш сбрасывается при смене конфига

**Паттерн:** Cache-Aside с fail-closed перепроверкой статуса (кеш-хит не отдаётся, если статус в БД подтвердить нельзя).

---

### 5. Слой базы данных

**ORM:** GORM + SQLite (mattn/go-sqlite3)

**Пул соединений:**
```go
MaxOpenConns     = 4   // WAL: many readers over one writer
MaxIdleConnsDB   = 4
ConnMaxLifetime  = 5m
ConnMaxIdleTime  = 2m
```
Пул из 4 соединений (`internal/config/constants.go`) заменил `MaxOpenConns = 1`:
одиночное соединение давало многодневные ожидания пула (`db_pool_waits_total`) при конкурентных
чтениях. SQLite в WAL-режиме допускает параллельных читателей, писатель
остаётся один.

**Миграции:** embedded SQL-файлы, применяются через `golang-migrate` на старте.
Текущая схема: **42 миграции** (`internal/database/migrations/*.up.sql`,
последняя — `042_broadcast_idempotency_key`). Таблиц в продовой
БД — 12: `invites`, `trial_requests`, `schema_migrations`, `nodes`, `plans`,
`plan_nodes`, `products`, `subscription_nodes`, `subscriptions`, `orders`,
`broadcasts`, `audit_log`. Журнал `audit_log` — append-only аудит (миграция
`039_create_audit_log`): модель, каталог событий и правила — `audit-log.md`.

**Транзакции используются для:**
- `CreateSubscription`: ревокация старой + создание новой (атомарно)
- `BindTrialSubscription`: проверка telegram_id < 0 → update (race-safe)

**Заказы/Продукты:**
- `Product` — продаваемый продукт подписки, привязанный к плану (имя, цена, длительность)
- `Order` — событие покупки с трекингом оплаты (pending/paid/expired/canceled)
- `ListActiveProducts`, `GetProductByID`, `ConfirmOrderPaidCAS`
- Миграция 017: таблица `orders` с CHECK-констрейнтом на status

**Индексы:**
```sql
CREATE INDEX idx_subscriptions_telegram_id    ON subscriptions(telegram_id);
CREATE INDEX idx_subscriptions_subscription_id ON subscriptions(subscription_id);
CREATE INDEX idx_subscriptions_expires_at     ON subscriptions(expires_at);
CREATE INDEX idx_subscriptions_last_request    ON subscriptions(last_request);
CREATE INDEX idx_subscriptions_invite_code     ON subscriptions(invite_code);
CREATE INDEX idx_subscriptions_referred_by     ON subscriptions(referred_by);
CREATE UNIQUE INDEX idx_invites_referrer_unique ON invites(referrer_tg_id);
CREATE INDEX idx_trial_requests_ip             ON trial_requests(ip);
CREATE INDEX idx_products_plan_id              ON products(plan_id);
CREATE INDEX idx_orders_subscription_id        ON orders(subscription_id);
CREATE INDEX idx_orders_status                 ON orders(status);
CREATE INDEX idx_orders_created_at             ON orders(created_at);
```

**Race-safe паттерны:**
- `BindTrialSubscription`: `UPDATE WHERE status = active AND telegram_id < 0 AND plan_id = <trial_plan_id>` + проверка `RowsAffected` (trial-подписки используют отрицательные `telegram_id`, колонки `is_trial` нет)
- `CleanupExpiredTrials`: claim в `expired`, внешний депровижининг, затем удаление; неудачные операции с панелью остаются ретраебельными
- `ApplyPlanToSubscription` / `MarkAllForRemoval`: держат per-subscription sync-лок на всём переходе состояния в БД
- `GetOrCreateInvite`: всегда возвращает старейший (канонический) код реферера.
  Гарантию «один код на реферера» обеспечивает UNIQUE-констрейнт и миграция 004
  (агрессивная дедупликация исторических дублей, накопившихся из-за того, что 004
  не применялась на legacy-БД из-за старого хака runMigrations). Миграция 005 теперь
  no-op-заглушка для линейной истории миграций. Коды, удалённые миграцией 004,
  исчезли навсегда (старые share-ссылки по ним будут отдавать 404).

---

### 6. Плавная остановка (graceful shutdown)

**Обработка сигналов:**
```bash
SIGINT  (Ctrl+C)  → graceful shutdown
SIGTERM (docker stop) → graceful shutdown
SIGQUIT (kill -3) → graceful shutdown (also handled)
```

**Последовательность остановки** (`cmd/bot/lifecycle.go` — `runEventLoop` + `gracefulShutdown`; deferred-зачистка веб-сервера, логгера и БД в `main()`):

1. Получен `ctx.Done()` → выход из event loop
2. `botAPI.StopReceivingUpdates()` — останавливает long polling, канал закрывается
3. Канал updates осушается (остаток отбрасывается)
4. Ожидание `updatesWg` (максимум 90 с) — все обработчики завершаются или уходят по таймауту
5. Ожидание фонового `wg` (backup, heartbeat, trial cleanup, sync/expire/orphan workers) (максимум 90 с)
6. Остановка cleanup кеша `subProxy`
7. `webServer.ready = false`
8. `webServer.Stop(ctx)` — остановка HTTP-сервера (таймаут 5 с)
9. Закрытие логгера, базы данных

**Таймауты:**
- `ShutdownTimeout = 90 с` (константа конфига) для Telegram-обработчиков и фоновых воркеров
- Остановка веб-сервера/access-log: контекст 5 с в `main()`
- Docker `stop_grace_period`: 90 с; фактическая длительность зависит от активной фазы остановки

**Безопасность:** запросы в полёте завершаются, новые апдейты не принимаются.

---

## Модель данных

### ER-диаграмма (текст)

```
┌─────────────────────────────────────────────────────────────┐
│                     subscriptions                           │
├─────────────────────────────────────────────────────────────┤
│ telegram_id          int64    UNIQUE INDEX                   │
│ username             string   INDEX                          │
│ client_id            string   NOT NULL UNIQUE                │
│ subscription_id      string   NOT NULL UNIQUE INDEX          │
│ expires_at          *time     INDEX (NULL = perpetual)       │
│ status               string   default: "active"  INDEX       │
│ invite_code         *string   INDEX                          │
│ plan_id              uint     INDEX (FK → plans)             │
│ referred_by         *int64    INDEX                          │
│ product_id          *uint     INDEX                          │
│ started_at          *time                                     │
│ price_paid_cents     int64    default: 0                     │
│ currency            *string   size:3                         │
│ devices              text     default:'[]' (JSON array)      │
│ ips                  text     default:'[]' (JSON array)      │
│ last_request        *time     INDEX (NULL until first /sub)  │
│ created_at           time     autoCreate                     │
│ updated_at           time     autoUpdate                     │
│ reminders_sent       int      NOT NULL default: 0 (bitmask: 3d/1d/3h)   │
│ traffic_reminders_sent int     NOT NULL default: 0 (bitmask: 90%/exhausted/reset) │
                               │
                               │ referred_by
                               ▼
                     ┌─────────────────────┐
                     │      invites        │
                     ├─────────────────────┤
                     │ code (PK)           │
                     │ referrer_tg_id (FK) │
                     │ created_at          │
                     └─────────────────────┘
                               │
                               │ 1:N (referrer → referrals)
                               ▼
                     (subscriptions.referred_by points here)

                     ┌─────────────────────┐
                     │   trial_requests    │
                     ├─────────────────────┤
                     │ id (PK)             │
                     │ ip (INDEX)          │
                     │ created_at          │
                     └─────────────────────┘
                               │
                               │ IP-based rate limit
                               ▼
                     (checked before trial creation)

┌─────────────────────────────────────────────────────────────┐
│                       products                              │
├─────────────────────────────────────────────────────────────┤
│ id (PK)              uint                                   │
│ plan_id              uint     INDEX  (FK → plans)           │
│ name                 string   VARCHAR(255) NOT NULL         │
│ duration_days        int      NOT NULL                      │
│ price_cents          int64    NOT NULL                      │
│ currency             char(3)  DEFAULT 'RUB'                 │
│ is_active            bool     DEFAULT true                  │
│ created_at           time     autoCreate                    │
│ updated_at           time     autoUpdate                    │
└─────────────────────────────────────────────────────────────┘
                               │
                               │ 1:N (product → orders)
                               ▼
┌─────────────────────────────────────────────────────────────┐
│                       orders                                │
├─────────────────────────────────────────────────────────────┤
│ id (PK)              uint                                   │
│ subscription_id      uint     NOT NULL  (FK → subscriptions)│
│ product_id           uint     NOT NULL  (FK → products)     │
│ status               text     NOT NULL                      │
│                     CHECK (status IN                       │
│                       'pending','paid','expired','canceled')│
│ amount_cents         int64    NOT NULL                      │
│ currency             char(3)  DEFAULT 'RUB'                 │
│ payment_provider     text                                  │
│ provider_payment_id  text     External payment ID          │
│ created_at           datetime NOT NULL                      │
│ paid_at              datetime  When payment confirmed       │
│ activated_at         datetime  When subscription activated  │
│ expires_at           datetime  Payment expiry (e.g. 30 min) │

┌─────────────────────────────────────────────────────────────┐
│                        nodes                                │
├─────────────────────────────────────────────────────────────┤
│ id (PK)              uint                                   │
│ name                 string   size:255                      │
│ is_active            bool     default: true                 │
│ host                 string   size:255                      │
│ api_token            string   size:255                      │
│ inbound_ids          text     JSON array (e.g. [1,2,3])     │
│ subscription_url     string   size:512                      │
│ type                 varchar  default: '3x-ui'              │
│ created_at           time     autoCreate                    │
│ updated_at           time     autoUpdate                    │
└─────────────────────────────────────────────────────────────┘
                               │
                               │ M2M via plan_nodes
                               ▼
┌─────────────────────────────────────────────────────────────┐
│                        plans                                │
├─────────────────────────────────────────────────────────────┤
│ id (PK)              uint                                   │
│ name                 string   size:50 UNIQUE                │
│ is_active            bool     not null default: true        │
│ devices_limit        int      default: 1                    │
│ traffic_limit        int64    default: 0 (0=unlimited)      │
│ created_at           time     autoCreate                    │
│ updated_at           time     autoUpdate                    │
└─────────────────────────────────────────────────────────────┘

┌─────────────────────────────────────────────────────────────┐
│                     plan_nodes (M2M)                        │
├─────────────────────────────────────────────────────────────┤
│ plan_id (PK, FK)     uint → plans.id                        │
│ node_id (PK, FK)     uint → nodes.id                        │
└─────────────────────────────────────────────────────────────┘

┌─────────────────────────────────────────────────────────────┐
│                  subscription_nodes                         │
├─────────────────────────────────────────────────────────────┤
│ subscription_id (PK, FK)  uint → subscriptions.id           │
│ node_id (PK, FK)          uint → nodes.id                   │
│ status                    SyncStatus (active/pending_*)     │
│ retry_count               int      default: 0               │
│ retry_at                 *time                               │
│ last_error               *text                               │
│ traffic_reset_done        bool     одноразовый сброс счётчика│
│                                  трафика выполнен в цикле   │
│ updated_at                time     autoUpdate               │
└─────────────────────────────────────────────────────────────┘

┌─────────────────────────────────────────────────────────────┐
│                      broadcasts                             │
├─────────────────────────────────────────────────────────────┤
│ id (PK)              uint                                   │
│ name                 string                                 │
│ message_text         text                                   │
│ filters              text     JSON-предикаты (см. ниже)     │
│ status               string   scheduled/running/completed/  │
│                               failed/canceled               │
│ planned_at           *time                                  │
│ started_at           *time                                  │
│ finished_at          *time                                  │
│ recipients_total     int      размер снапшота аудитории     │
│ recipients_state     text     JSON: снапшот + статусы       │
│                               получателей                   │
│ sent_count / blocked_count / failed_count / unreachable_count│
│ delivery_report      text     JSON-итоги доставки           │
│ last_error           string                                 │
│ retry_at / retry_count        exponential backoff кампании  │
│ idempotency_key      *string  UNIQUE (миграция 042)         │
│ created_at           time     autoCreate                    │
│ updated_at           time     autoUpdate                    │
└─────────────────────────────────────────────────────────────┘

┌─────────────────────────────────────────────────────────────┐
│                       audit_log                             │
├─────────────────────────────────────────────────────────────┤
│ id (PK)              uint (AUTOINCREMENT)                   │
│ entity_type          string                                 │
│ entity_id            string (NULL для system-событий)       │
│ event                string                                 │
│ actor_type           string   user/admin/worker/            │
│                               payment_provider/system       │
│ actor_id             string   telegram_id админа/юзера,     │
│                               имя воркера, "0" = панель     │
│ old_state / new_state text   JSON: только изменившиеся поля │
│ details              text     JSON, default '{}'            │
│ created_at           datetime                               │
└─────────────────────────────────────────────────────────────┘

**Sync-статусы:** active | pending_add | pending_remove | pending_update
└─────────────────────────────────────────────────────────────┘

**Статусы заказа:**
- `pending` — оплата начата, ждёт подтверждения
- `paid` — оплата подтверждена, подписка активирована
- `expired` — платёжное окно истекло (например, 30 мин без оплаты)
- `canceled` — отменён пользователем или системой

**Индексы:**
- `idx_orders_subscription_id` — быстрый поиск заказов по подписке
- `idx_orders_status` — фильтрация по статусу
- `idx_orders_created_at` — хронологический порядок
- `idx_products_plan_id` — быстрый поиск продуктов по плану
```

**Смысл индексов:**
- `telegram_id + status` → быстрый поиск активной подписки пользователя
- `subscription_id` → быстрый поиск `/sub/{subID}`
- `expires_at` → зачистка истёкших подписок
- `referred_by` → запрос статистики рефералов
- `last_request` → запросы «последней активности» (когда клиент в последний раз забирал подписку)

---

## Схема конфигурации

Конфигурация загружается из **плоских переменных окружения** (не вложенный YAML) через `internal/flag`
и валидируется в `internal/config/config.go`. Обязательные переменные должны быть заданы, иначе `Load()` падает.

| Env-переменная | Тип | Дефолт | Примечание |
|---------|------|---------|-------|
| `TELEGRAM_BOT_TOKEN` | string | — (обязательна) | формат `number:token` |
| `TELEGRAM_ADMIN_ID` | int64 | — (обязательна) | должно быть положительным |
| `GLOBAL_SUB_URL` | URL | — (обязательна) | например `https://vpn.example.com/sub/` (завершающий `/` добавляется) |
| `DATABASE_PATH` | string | `./data/rs8kvn.db` | путь к файлу SQLite |
| `LOG_FILE_PATH` | string | `./data/bot.log` | |
| `LOG_LEVEL` | enum | `info` | `debug`\|`info`\|`warn`\|`error` |
| `HEARTBEAT_URL` | URL | пусто (выключено) | только http/https |
| `HEARTBEAT_INTERVAL` | int (с) | `300` | минимум `10` |
| `SENTRY_DSN` | URL | пусто (выключено) | только http/https |
| `WEB_SERVER_PORT` | int | `8880` | `1`–`65535` |
| `SITE_URL` | URL | `https://vpn.site` | только http/https |
| `TRIAL_DURATION_HOURS` | int | `3` | `1`–`168` |
| `TRIAL_RATE_LIMIT` | int | `3` | `1`–`100` (на IP в час) |
| `CONTACT_USERNAME` | string | `''` | контакт поддержки |
| `DONATE_CARD_NUMBER` | string | `''` | |
| `DONATE_URL` | string | `''` | |
| `DONATE_ENABLED` | bool | `true` | включатель кнопки «☕ Донат» в главном меню |
| `SUBSERVER_ACCESS_LOG` | path | `''` (выключено) | опциональный access log |
| `ADMIN_TOKEN` | string | `''` | Пустой токен — панель не стартует |
| `ADMIN_LISTEN` | host:port | `127.0.0.1:8881` | Не-loopback бинд = WARN в логе |
| `AUDIT_LOG_RETENTION_DAYS` | int | `180` | `0` = дефолт, максимум 3650 |

**Сидирование:** `xui_seed` **не существует**. Ноды настраиваются админ-командами / через БД, не через env.
Автосидируются только **планы** по умолчанию (`trial`, `free`) — когда таблица `plans` пуста
(`internal/database/service.go`).

---

## Sequence-диаграммы

### Пользователь получает подписку

```
User           Telegram       Bot (main)     Handler      XUI Panel       DB
  │                │              │              │             │             │
  │ /start         │              │              │             │             │
  │───────────────►│              │              │             │             │
  │                │ update       │              │             │             │
  │                │─────────────►│              │             │             │
  │                │              │ route        │             │             │
  │                │              │─────────────►│             │             │
  │                │              │              │ HandleStart │             │
  │                │              │              │────────────►│             │
  │                │              │              │            SendMessage  │
  │                │              │              │ (main menu) │           │
  │                │              │              │◄────────────┤             │
  │                │              │              │             │             │
  │ Click "Get sub"│              │              │             │             │
  │                │ callback     │              │             │             │
  │───────────────►│              │              │             │             │
  │                │ cb query     │              │             │             │
  │                │─────────────►│              │             │             │
  │                │              │ HandleCallback│             │             │
  │                │              │─────────────►│             │             │
  │                │              │              │ createSub   │             │
  │                │              │              │────────────►│             │
  │                │              │              │            GenerateUUID │
  │                │              │              │            ┌───────────┘
  │                │              │              │            │ Resolve Plan/Nodes
  │                │              │              │            │───────────►
  │                │              │              │            │   Plan + Nodes
  │                │              │              │            │◄───────────
  │                │              │              │ BuildURLs  │
  │                │              │              │            │ XUI.AddClient (per node)
  │                │              │              │            │───────────►
  │                │              │              │            │  201 Created
  │                │              │              │            │◄───────────
  │                │              │              │ Create subscription_nodes (pending_add)
  │                │              │              │            │ DB Create
  │                │              │              │            │───────────►
  │                │              │              │            │  INSERT OK
  │                │              │              │            │◄───────────
  │                │              │              │ Cache Set  │
  │                │              │              │ Sync ↑     │
  │                │              │              │ Notify ↓   │
  │                │              │              │◄───────────┤
  │                │              │ SendMessage  │             │
  │                │              │ (with URL+QR)│             │
  │                │              │◄─────────────┤             │
  │                │              │              │             │
  │                │ Message      │              │             │
  │◄───────────────│              │              │             │
  │
  │ (Background queue workers sync subscription_nodes -> active)
```
---

## Абстракция VPN-клиента (internal/vpn/)

Пакет `vpn` даёт единый интерфейс провизии VPN-подписок для разных типов панелей.

```go
type Client interface {
    CreateSubscription(ctx context.Context, provision SubscriptionProvision) error
    UpdateSubscription(ctx context.Context, provision SubscriptionProvision) error
    DeleteSubscription(ctx context.Context, provision SubscriptionProvision) error
    Close() error
}
```

**Фабрика:** `NewClient(cfg Config) (Client, error)` маршрутизирует по `NodeType`:
- `NodeType3xUI` → `ThreeXUIClient` (оборачивает `xui.Client`, обходит ID инбаундов)
- `NodeTypeProxman` → `ProxmanClient` (прямой HTTP webhook, update — no-op)
- `NodeTypeFetch` → `FetchClient` (read-only HTTP fetch, все методы — no-op)

**Классификация ошибок:**
- `ErrSubscriptionAlreadyExists` — заворачивается, когда create падает с "already exists"/"duplicate"
- `ErrSubscriptionNotFound` — заворачивается, когда delete падает с "not found"/"does not exist"
- `ErrNotImplemented` — неподдерживаемая операция для типа ноды

**Клиенты на ноду:** каждая `database.Node` получает свой экземпляр `vpn.Client`, созданный на старте. `SyncService` держит `map[uint]vpn.Client` с ключом по ID ноды.

---

## Справочник типов нод

Система поддерживает три типа нод, хранимых в колонке `nodes.type` (`VARCHAR(10)`). Тип определяет, как нода провизирует VPN-клиентов и как subserver забирает прокси-конфигурацию.

### `3x-ui` — панель 3X-UI

Полное управление жизненным циклом через REST API 3x-ui.

| Операция | Поведение |
|-----------|-----------|
| Создать | `AddClientWithID` на каждом ID инбаунда через `xui.Client` |
| Обновить | `UpdateClient` (лимиты трафика, срок) |
| Удалить | `DeleteClient` по email |
| URL сабсервера | `subscription_url + "/" + subID` |

**Сквозной сценарий:**
1. Подписка создана → запись `pending_add` в `subscription_nodes`
2. `SyncService` вызывает `ThreeXUIClient.CreateSubscription` → затем всегда `UpdateSubscription` (панель v3.13 молча пропускает `add` уже привязанного клиента) → best-effort `ResetTraffic` → статус `active`
3. Запрос subserver `/sub/{id}` → HTTP GET на `subscription_url/subID` → 3x-ui возвращает прокси-конфиги
4. Подписка удалена → `pending_remove` → `DeleteClient` на панели → строка удалена

### `proxman` — вебхук Proxman

Провизия через HTTP webhook-события. Операции обновления нет (payload webhook не несёт полей трафика/срока).

| Операция | Поведение |
|-----------|-----------|
| Создать | POST-событие `subscription.create` на хост ноды |
| Обновить | Без действий (возвращает `nil`) |
| Удалить | POST-событие `subscription.delete` на хост ноды |
| URL сабсервера | `subscription_url + "/" + subID` |

**Сквозной сценарий:**
1. Подписка создана → `pending_add` → `ProxmanClient.CreateSubscription` отправляет webhook → статус `active`
2. Запрос subserver → HTTP GET на `subscription_url/subID` → proxman возвращает прокси-конфиги
3. Подписка удалена → `pending_remove` → `ProxmanClient.DeleteSubscription` отправляет webhook → строка удалена

### `fetch` — HTTP-запрос только на чтение

Провизии нет вовсе. `subscription_url` указывает прямо на HTTP-эндпоинт, отдающий прокси-конфигурацию. Все методы `vpn.Client` — ничего не делают.

| Операция | Поведение |
|-----------|-----------|
| Создать | Без действий (возвращает `nil`) |
| Обновить | Без действий (возвращает `nil`) |
| Удалить | Без действий (возвращает `nil`) |
| URL сабсервера | `subscription_url` используется как есть (без `subID`) |

**Сквозной сценарий:**
1. Подписка создана → `pending_add` → `FetchClient.CreateSubscription` (no-op) → статус `active`
2. Запрос subserver `/sub/{id}` → HTTP GET прямо на `subscription_url` → upstream возвращает прокси-конфиги
3. Подписка удалена → `pending_remove` → `FetchClient.DeleteSubscription` (no-op) → строка удалена

Тип `fetch` удобен для агрегации внешних источников подписок, не поддерживающих управление клиентами, — бот просто проксирует их ответ пользователю.

## Пайплайн синхронизации подписок (internal/service/sync.go)

`SyncService` управляет синхронизацией подписок с VPN-нодами через 4-статусную машину.

### Машина состояний

```
┌──────────────┐
│ pending_add  │ ── Create + Update + ResetTraffic() ──→ ┌──────────┐
└──────────────┘                                         │  active  │
┌──────────────┐ ── Update + ResetTraffic() ────────────→ └──────────┘
│pending_update│                                              │
└──────────────┘                                              │ DeleteSubscription()
┌──────────────┐ ◄───────────────────────────────────────────┘
│pending_remove│ ── delete row ──→ (gone)
└──────────────┘
```
### Операции

| Метод | Описание |
|--------|-------------|
| `SyncSubscription` | Синхронизация одной подписки по всем её нодам |
| `SyncPendingNodes` | Обход всех записей `pending_*`, обработка с ретраями |
| `ReconcilePlanNodes` | Добавление/удаление нод при смене плана |
| `ReconcileOrphanedClients` | Восстановление потерянных очередей нод и ревокация полностью депровижиненных подписок |

Правила переходов (mark / add / remove над `subscription_nodes`) живут в одной
реализации — `plan_reconcile.go` (`reconcilePlanNodesCore` + шов `planNodeStore`
с адаптером `DatabaseService` и адаптером `*gorm.DB`). Фоновый путь выполняет её
best-effort: для `revoked` подписки план не рассматривается — все
привязки доснимаются в `pending_remove` (`finishRevokedSubscription`), прочие
ошибки нод собираются через `errors.Join`; платёжный CAS-путь
(`ApplyPlanToSubscriptionInTx`) выполняет её fail-fast без этого revoked-шага (CAS
уже выставил подписке `active` — оплата ре-активирует revoked-подписку).
Паритет путей закреплён тестом `TestApplyPlan_Parity_BackgroundAndTxSameEndState`.

### Конкурентность
- Per-subscription блокировка через `lockSubscription(subscriptionID)` — исключает параллельную синхронизацию одной подписки
- Записи локов зачищаются, когда последний ожидающий отпускает лок (не даёт карте расти безгранично)

### Фоновые воркеры

| Воркер | Расписание | Описание |
|--------|----------|-------------|
| `BackupScheduler` | Ежедневно в 03:00 | WAL checkpoint, бэкап БД и ротация |
| `TrialCleanupScheduler` | Сразу на старте, затем каждые 3 ч | Депровижинит и удаляет истёкшие анонимные trial |
| `SubscriptionSyncWorker` | Сразу на старте, затем каждые 5 мин | Обрабатывает `pending_*` с экспоненциальным backoff |
| `SubscriptionExpireWorker` | Сразу на старте, затем каждый час | Истекает платные подписки с прошедшим `expires_at` |
| `SubscriptionTrafficWorker` | Сразу на старте, затем каждый час | Шлёт предупреждения квоты (90%/исчерпан) на тарифах с лимитом и реактивирует клиентов после сброса трафика |
| `SubscriptionReminderWorker` | Сразу на старте, затем каждые 30 мин | Шлёт идемпотентные напоминания об истечении 3д/1д/3ч |
| `BroadcastWorker` (internal/bot/broadcast_worker.go) | Каждые 15 с | Клеймит кампании в scheduled/running, доставляет по снапшотам получателей батчами по 100; retry с экспоненциальным backoff 5 с → 15 мин (см. `broadcast.md`) |
| `OrphanReconciler` | Через 30 с, затем каждые 8 ч | Восстанавливает потерянные очереди и ревоцирует полностью депровижиненные подписки |
| `Heartbeat` | Настроенный интервал, по умолчанию 5 мин | Шлёт опциональный heartbeat внешнему мониторингу |

### Поведение ретраев
- Отмена caller-контекста (`context.Canceled`/`DeadlineExceeded`) не пишет retry-метаданные — проход прерывается, следующая попытка подхватит запись
- Ретраебельные (сетевые таймауты по `utils.IsRetryable`, транзиентная недоступность ноды `errNodeUnavailable`, contention write-lock SQLite по `isTransientDBError` — `SQLITE_BUSY`/`SQLITE_LOCKED`, типизированно или по тексту, но никогда внутри не-200-тела): `retry_count` растёт, `retry_at` выставляется экспоненциальным backoff с потолком `maxSyncRetries` (10, ~5.6 ч)
- Неретраебельные (панель ответила и отказала: не-200, запись не найдена, уже занято; терминальные ошибки БД вроде нарушений констрейнтов) — парковка сразу, без ладдера
- Исчерпанный ладдер паркует ноду: `retry_at` уводится в далёкое будущее (`parkedRetryAt`), терминальная причина остаётся в `last_error`; любой легитимный повторный переход статуса сбрасывает retry-метаданные и освобождает ноду (нет пятого статуса, нет миграции)
- Освобождение парковки по восстановлению ноды (`Ping` OK, `releaseRecoveredNodes`) распространяется только на биндинги, запаркованные после исчерпания ладдера (`retry_count == maxSyncRetries`). Терминальный отказ панели (`retry_count < maxSyncRetries`) доступностью ноды не воскрешается: повтор детерминированного отказа бессмыслен
- Колонка `last_error` хранит последнее сообщение об ошибке
- `SyncPendingNodes` возвращает агрегированную ошибку (`errors.Join`) при частичных сбоях
- `pending_update`, чей клиент на панели исчез (`vpn.ErrSubscriptionNotFound`), переоткрывается как `pending_add` (путь создания) вместо ретрая невозможного update

---

## Эксплуатационные нюансы

### Платежи и заказы (Platega)

- **Точка входа:** `POST /payment/callback` — цепочка гвардов 405/503/401/400/200; тело ≤256 КиБ, `UseNumber`, ровно один JSON-документ.
- **Подтверждение:** `CONFIRMED` → `OrderService.ConfirmPayment`: атомарный CAS `pending → paid` + применение плана + сверка нод в одной транзакции (`ConfirmOrderPaidCAS` + `ApplyPlanInTxFn`). Пост-коммитная `SyncSubscription` — best-effort (бюджет ≤20 с, фоновый воркер повторяет).
- **Позднее подтверждение:** `CONFIRMED` для заказа `expired`/`canceled` никогда его не активирует — деньги уходят на ручной разбор (возврат или ручная активация), админ получает алерт `late_confirmed_callback`. Гонка описана в `doc/archive/platega-T3.md` §5.4.
- **Чарджбек:** `CHARGEBACKED` на оплаченном заказе понижает подписку до free-плана, если у пользователя нет другого оплаченного заказа; при наличии доступ сохраняется для ручного разбора.
- **Срок ссылки:** задаёт провайдер (`expiresIn` Platega), он хранится как абсолютный UTC `payment_expires_at`; сохранённая ссылка переиспользуется. Только новый `RequestPayment` после истечения переводит заказ в `expired`.
- **Уведомления админу** (best-effort Markdown): активация (`notifyAdminPaid`, `🆕 Покупка` vs `🔄 Продление`), чарджбек (`notifyAdminChargeback`), любая проблема интеграции → `NotifyPaymentIssue` + `payment_issues_total{event}`. Повторные callbacks молчат.
- **Метрики:** `payment_operations_total`, `payment_operation_duration_seconds`, `payment_amount_cents_total{confirmed,chargeback}`, `payment_issues_total` — полный справочник в `monitoring.md`.

### 3x-ui: умолчания клиента

- **Email:** `trial_{subID}` для триала, `{username}` для обычной подписки.
- **Профиль:** в панель уходит `reset: 30` (`config.SubscriptionResetDay`, дней от создания); авто-сброс работает только при `ExpiresAt > 0`. Новый клиент создаётся на free-плане с `ExpiresAt = NULL`.
- **Переход между планами:** при смене тарифа на панель всегда пишутся настройки целевого плана, а не профиль, оставшийся от предыдущего. Для любого плана с лимитом трафика (free и платные) это продуктовый профиль (`reset: 30`, `resetDay: 0`, `resetMax: 0`, `trafficReset: monthly`, `trafficResetDay: 1`); для trial — `reset=0`/`trafficReset=never`; для безлимитного плана профиль не задаётся (`reset=0`/`never`) и панельная expiry не выставляется. Профиль из панели (`reset=0`/`never` после premium или правки админа) при плановой синхронизации не переносится.
- **Create + update:** после `clients/add` синхронизация всегда отправляет `clients/update` с тем же provision и best-effort `resetTraffic/{email}`. Причина — 3x-ui v3.13 молча пропускает `add` для клиента, уже привязанного к инбаунду (см. «Контракт API панели 3x-ui» §4.1); без update панель оставляет старые лимиты/профиль, а при даунгрейде старый счётчик трафика может превысить новый лимит. Если update после успешного `add` отказывает терминально, `SyncService` сверяет клиента на панели (`GET /clients/get/{email}`): при совпадении целевого конфига привязка активируется — запись уже выполнена и повторять отказавший update незачем; при временной ошибке чтения привязка остаётся `pending_add` и планируется повтор; в остальных случаях привязка паркуется.
- **Flow:** читается из inbound (`GET /panel/api/inbounds/get/{id}`); `tcp` → `xtls-rprx-vision`, `xhttp/h2/ws/grpc` → `""`. Неудачное чтение валит вызов — flow не угадывается (раздел 4.8).
- **Мульти-inbound:** `nodes.inbound_ids` — JSON-массив; создание отправляет все инбаунды одной flow-группы одним вызовом `{client, inboundIds}` (раздел 4.5).

### Триалы

- **Cookie:** `rs8kvn_trial_{code}` (HttpOnly, Secure, SameSite=Strict) не даёт повторно выдать триал в течение `TRIAL_DURATION_HOURS` (по умолчанию 3 ч).
- **Очистка:** истёкшие триалы удаляются через `DELETE … RETURNING` — атомарно против гонки с `BindTrialSubscription`; окно `trial_requests` — 1 час + 1 с буфер.

## Метрики Prometheus (internal/metrics/)

Бот отдаёт эндпоинт `/metrics` (через `promhttp.Handler()`) на порту HTTP-сервера.

| Метрика | Тип | Лейблы | Описание |
|--------|------|--------|-------------|
| `http_requests_total` | Counter | method, path, status | Всего HTTP-запросов |
| `http_request_duration_seconds` | Histogram | method, path | Задержка HTTP-запросов |
| `bot_updates_total` | Counter | command, result | Апдейты бота (success/error/rate_limited) |
| `bot_update_duration_seconds` | Histogram | — | Время обработки апдейта |
| `subserver_source_fetch_total` | Counter | `result`, `format` | Результаты загрузки upstream-источников |
| `subserver_source_fetch_duration_seconds` | Histogram | `result` | Длительность загрузки upstream-источников |
| `cache_hits_total` / `cache_misses_total` | Counter | cache | Хиты/промахи кеша |
| `bot_orphaned_clients_revoked_total` | Counter | — | Ревокации orphan-подписок при reconcile |
| `subserver_cache_invalidations_total` | Counter | `reason` | Инвалидации кеша по причине |
| `subserver_no_items_total` | Counter | — | Запросы без единого элемента |

**Нормализация путей:** `/i/{code}` → `/i/:code`, `/sub/{id}` → `/sub/:id` (снижает кардинальность).

---

## Журнал решений

| Дата | Решение | Обоснование |
|------|----------|-----------|
| 2026-01 | SQLite вместо PostgreSQL | Проще деплой, один файл, достаточно для <10k пользователей |
| 2026-01 | In-memory кеши вместо Redis | Без внешней зависимости; размеры кешей ограничены (1000 записей) |
| 2026-02 | Long polling вместо webhook | Проще деплой (публичный HTTPS не нужен), одиночный инстанс |
| 2026-02 | GORM вместо sqlx | Быстрее разработка, миграции из коробки, поддержка связей |
| 2026-03 | Отдельный пакет subserver | Переиспользуемая логика сервера подписок, чистое разделение |
| 2026-03 | Circuit breaker на XUI | Предотвращение каскадных сбоев при падении панели (удалён как мёртвый код в 406995b, 2026-11) |
| 2026-04 | Перезагрузка subserver каждые 5 мин | Баланс свежести конфига и файлового I/O |
| 2026-04 | Rate limiting token bucket | Стандартный алгоритм, изоляция по пользователям, настраиваемый |
| 2026-04 | Ежедневный бэкап в 03:00 | Низкотрафикный период, WAL checkpoint даёт консистентность |
| 2026-05 | Мульти-нодовая абстракция VPN (vpn/) | Поддержка нескольких панелей 3x-ui/proxman, маршрутизация по типу ноды |
| 2026-05 | Модель планов и цен | Планы с devices_limit, traffic_limit; продукты с длительностью/ценой |
| 2026-06 | Пайплайн синхронизации подписок | 4-статусная машина (subscription_nodes) с per-sub локом |
| 2026-06 | Метрики Prometheus | Эндпоинт `/metrics` с HTTP, bot, XUI, DB, cache метриками |
| 2026-07 | Security hardening (S2/S3/A1) | Правый IP из X-Forwarded-For, allowlist URL-схем, разрыв зависимости web→bot |
| 2026-10 | `/sub/{subID}` возвращает JSON-массив Xray-конфигов | Форма тела по XTLS Subscription Standards; клиенты (v2rayNG) импортируют один профиль на элемент массива — одиночный объект схлопывал бы N нод в одну |

---

## Админ-панель (`admin/`)

Веб-панель администратора — Svelte SPA + Go API в одном процессе бота
(`admin/server.go`): 51 путь `GET/POST/PUT/DELETE /admin/api/*` (session,
overview, plans, plan-nodes, products, nodes + health, orders, revenue +
payment config, broadcasts, invites, audit, trials, sync-queue,
subscriptions) и `GET /admin/` → SPA из `admin/dist`.
Доступ — Bearer `ADMIN_TOKEN` (`crypto/subtle`), rate limit неудачных
авторизаций 10/мин на IP (`admin/authlimit.go`). Правила доступа, формат API,
границы мутаций и аудит панельных действий (`actor_id=0`) зафиксированы в
`doc/adr/0002-admin-panel-contract.md`; экран рассылок — `broadcast.md`.

### Известные ограничения

Из аудита 2026-11-28 (полный отчёт — `doc/archive/admin-production-readiness.md`) остаются осознанные компромиссы:

- **W8.** `WriteTimeout = 5 min` на весь `admin.Server` — глобальная уступка ради синхронной деактивации заблокировавших. Операция ограничена 25 немедленными sync на прогон, но при медленных нодах худший случай может превысить бюджет; надёжнее вынести её в фоновую с опросом статуса.
- **W3.** Reconcile нод плана последовательный: на большом плане запрос может упереться в таймаут уже после коммита набора нод. DB-фаза идемпотентна, повтор безопасен, но ручной retry оператора пока обязателен.
- **W2.** Reload после мутации пересобирает снимок целиком; ошибка одной ноды оставляет старый снимок до следующей мутации или рестарта (залогировано).

---

## Фильтры рассылок

Система рассылок поддерживает фильтрацию получателей JSON-предикатами, хранимыми в `broadcasts.filters`. Фильтры применяются на стороне сервера SQL WHERE-условиями — это даёт масштабируемость.

### Схема фильтров

```json
{
  "plan_type": "paid",
  "subscription_status": "active",
  "registered_after": "2026-01-01T00:00:00Z",
  "registered_before": "2026-06-01T00:00:00Z",
  "inactive_days": 30,
  "ever_paid": true
}
```

Все поля опциональны. Пустой фильтр `{}` = все активные пользователи.

### Поля фильтров

| Поле | Тип | SQL-условие | Примечание |
|-------|------|---------------|-------|
| `plan_type` | `string` | `"paid"`: `product_id IS NOT NULL OR price_paid_cents > 0`; `"free"`: free-план И `product_id IS NULL` И `price_paid_cents <= 0` | только `"paid"` или `"free"` |
| `subscription_status` | `string` | `status = ?` | по умолчанию `"active"` |
| `registered_after` | `*time.Time` | `created_at >= ?` | включительно |
| `registered_before` | `*time.Time` | `created_at <= ?` | включительно |
| `inactive_days` | `*int` | `last_request < datetime('now', '-N days')` | `0` = ни разу не обращались |
| `ever_paid` | `*bool` | `id IN (SELECT subscription_id FROM orders WHERE status='paid')` | историческая проверка |

### Комбинация фильтров

Все активные фильтры объединяются через **AND**:

```
WHERE telegram_id > 0
  AND status = 'active'
  AND (product_id IS NOT NULL OR price_paid_cents > 0)
  AND created_at >= '2026-01-01'
  AND last_request < datetime('now', '-30 days')
  AND id IN (SELECT subscription_id FROM orders WHERE status = 'paid')
```

### UX-флоу

UX-флоу ботовского wizard `/broadcast` удалён: рассылки живут в админ-панели —
создание, фильтры аудитории, расписание и история на экране «Рассылки»
(`admin/src/views/Broadcasts.svelte`). Жизненный цикл кампании, состояние
получателей и параметры доставки — см. `broadcast.md`; передача ответственности
бот → панель — `specs/admin/06-broadcasts.md`.

### Важные детали реализации

1. **`PricePaidCents` НЕ кумулятивно** — хранит цену текущего продукта, а не суммарные траты. Для исторической проверки оплат используется таблица `orders` (фильтр `ever_paid`).

2. **Определение плана идёт по таблице `plans`** — фильтр `plan_type` находит free-план по стабильному `plans.name = 'free'`, но право на категорию решает платёжное состояние: `"paid"` = `product_id IS NOT NULL OR price_paid_cents > 0` (даже на free-плане), `"free"` = free-план И `product_id IS NULL` И `price_paid_cents <= 0`.

3. **Совместимость с SQLite** — арифметика дат использует синтаксис `datetime('now', '-N days')`, а не PostgreSQL `INTERVAL`.

4. **Производительность** — все фильтры применяются на уровне SQL (подзапрос для `ever_paid`), без фильтрации в памяти. Масштабируется на тысячи пользователей.

---

## Перспективы

| Область | Возможное улучшение | Приоритет |
|------|----------------------|----------|
| **БД** | Переезд на PostgreSQL для горизонтального масштабирования | P2 (когда >10k пользователей) |
| **Кеш** | Redis для общего кеша нескольких инстансов бота | P3 (при горизонтальном масштабировании) |
| **Rate limiting** | Распределённый rate limiting через Redis (per-IP) | P2 (защита от DDoS) |
| **Proxy** | Поддержка нескольких XUI-панелей (шардирование) | Готово — мульти-нода через абстракцию vpn/ |
| **Auth** | Админ-панель (веб-UI) | Готово — Bearer `ADMIN_TOKEN`, ADR-0002 |
| **Testing** | Property-based тестирование (quickcheck) | P2 (качество) |
| **CI/CD** | Автоматическое сканирование безопасности | Частично — gosec в CI (`docker.yml`); Trivy не подключён |
| **Deployment** | Helm-чарт для Kubernetes | P2 (если используется k8s) |

---

### N. Воркер напоминаний об истечении (internal/scheduler/subscription_reminder_worker.go)

Worker каждые 30 минут выбирает активные платные подписки, у которых `expires_at` попадает в окна 3д / 1д / 3ч. Для каждого окна `SubscriptionService.SendExpiryReminder()` атомарно claim-ит bit только при неизменном сроке и отправляет продающее MarkdownV2-сообщение с преимуществами Premium, ссылкой на подписку и inline-кнопкой `💎 Продлить Premium` (`buy_premium_list`). При ошибке Telegram claim освобождается для повторной попытки. Повторы при пересекающихся окнах и параллельных вызовах исключаются условным claim по `subscriptions.reminders_sent`. При продлении (`RenewSubscription`) маска сбрасывается в `0` в одной транзакции с обновлением подписки и созданием order. Подписки без `expires_at`, а также free/trial планы не участвуют. Метрики: `subscription_reminders_total{window,result}` и `subscription_reminder_runs_total`.

### O. Воркер трафик-уведомлений (internal/scheduler/subscription_traffic_worker.go)

Worker каждые 60 минут обрабатывает активные подписки, привязанные к тарифам с ненулевым лимитом трафика (`plans.traffic_limit > 0`). Для каждой подписки `SubscriptionService.ProcessTrafficNotifications()` опрашивает живые 3x-ui ноды (`GetClientTraffic`) и, не чаще одного раза на условие (атомарный claim по bitmask `subscriptions.traffic_reminders_sent`), выполняет один из трёх сценариев:

1. **90%** — клиент включён, исчерпано ≥90% лимита: продающее сообщение «осталось меньше 10%» с inline-кнопкой `💎 Перейти на Premium` (`buy_premium_list`).
2. **Исчерпан** — использовано ≥100% лимита, панель отключила клиента: сообщение «Доступ приостановлен» (трафик исчерпан и VPN отключён) с кнопкой Premium. Клиент **не** перевключается автоматически — предлагается покупка Premium.
3. **Сброшен + включён** — счётчик трафика сброшен (`used < limit`), но панель оставила клиента выключенным: воркер **включает клиента** через `UpdateClient(Enable=true)` и шлёт простое сообщение «трафик сброшен — ты снова в сети» без продажи (без кнопки Premium).

При ошибке Telegram claim освобождается для повторной попытки (best-effort; по-нодные сбои логируются как `Warn` и обработка продолжается). На клиентов без traffic-лимита и на free/trial планы воркер не действует. Метрики: `traffic_notifications_total{kind,result}` и `traffic_notification_runs_total`. Миграция: `internal/database/migrations/038_add_traffic_reminders_sent.{up,down}.sql`.

---

## История рефакторинга

Очередь кандидатов из `CONTEXT.md` (обзор 2026-07-09) закрыта 2026-11-01:

- кандидат 1 — circuit breaker XUI удалён как мёртвый код (коммит `406995b`);
- кандидат 2 — закрыт единым реестром `service.NodeClients` (`580e65a`);
- кандидат 3 — proxman получил Bearer + лимит размера ранее, retry сетевых сбоев
  добавлен (`utils.RetryWithBackoff`, идемпотентные EventID; `d744abc`). Отдельный
  общий пакет `httpx` не заведён — дублирование конфигурации транспорта в двух
  адаптерах сознательно принято;
- кандидат 4 — закрыт единым `SyncService.buildNodeProvision` (`11297e7`);
- кандидат 5 — закрыт `reconcilePlanNodesCore` (`ApplyPlanToSubscription`/`InTx`);
- кандидат 6 — `*Cache` встроен в `subserver.Service`, pass-through методы
  удалены (`e723650`);
- кандидат 7 — timeout применяется один раз в `HandleUpdate` на диспетчеризации
  (`withTimeout`), прологи в admin/command handlers снесены
  (см. `TestHandleUpdate_AppliesTimeoutAtDispatch` в `internal/bot/handlers_test.go`).

---

## Контракт API панели 3x-ui (v3.11.0)

Проверенные факты о панели, с которой работает бот. Источники: живая панель
(`<panel-host>/pnl`, доступ через Bearer-токен ноды) и исходники
панели `MHSanaei/3x-ui` **тега `v3.11.0`** (`internal/web/service/client_crud.go`,
`internal/web/controller/api.go`, `internal/web/controller/client.go`,
`internal/web/service/inbound_traffic.go`, `internal/web/service/panel/api_token.go`)
и официальная спецификация `docs/public/openapi.json` того же тега.
Дата проверки: **2026-11-02** (сверка с openapi + исходниками v3.11.0).
Живая панель: `currentVersion: 3.11.0`
(`GET /panel/api/server/getPanelUpdateInfo`, Xray `26.10.21`).

Документ существует, чтобы контракт не пришлось выяснять заново по живому
доступу к панели. Всё, что ниже помечено «проверено», воспроизводится
read-only запросами или из исходников панели.

## 1. Конверт ответа

Все клиентские эндпоинты отвечают **HTTP 200**, включая ошибки. Тела ответа:

```json
{ "success": true|false, "msg": "текст ошибки", "obj": {} | null }
```

Структурных кодов ошибок (`code`, `status`, тип ошибки) **нет** — только
`success` + `msg`. Поэтому классификация ошибок в боте опирается на текст `msg`;
это осознанный контракт, а не временная заглушка. Соответствующие строки
перечислены в разделе 3 и закреплены тестами в `internal/xui`.

## 2. Эндпоинты, которые использует бот

| Эндпоинт | Метод | Назначение в боте |
|---|---|---|
| `/panel/api/clients/add` | POST | создание клиента (`xui.Client.AddClientWithID`) |
| `/panel/api/clients/update/{email}?inboundIds=…` | POST | обновление клиента (`xui.Client.UpdateClient`), скоуп — инбаунды одной flow-группы (раздел 4.5) |
| `/panel/api/clients/del/{email}` | POST | удаление клиента (`xui.Client.DeleteClient`); без `keepTraffic=1` панель удаляет и строку трафика (раздел 4.6) |
| `/panel/api/clients/resetTraffic/{email}` | POST | сброс счётчика трафика (`xui.Client.ResetTraffic`) |
| `/panel/api/clients/traffic/{email}` | GET | чтение трафика (`xui.Client.GetClientTraffic`) |
| `/panel/api/clients/get/{email}` | GET | **полная карточка клиента**, включая профиль авто-renew (`xui.Client.GetClientByEmail`) |
| `/panel/api/inbounds/get/{id}` | GET | чтение инбаунда (`xui.Client.GetInbound`) |
| `/panel/api/server/status` | GET | проверка живости панели (`xui.Client.Ping`) |

### 2.1. Форма `GET /panel/api/clients/get/{email}` (проверено)

```json
{
  "success": true,
  "msg": "",
  "obj": {
    "client": { "email": "...", "reset": 30, "resetDay": 0, "resetMax": 0,
                "resetWeekday": 0, "trafficReset": "monthly", "trafficResetDay": 1,
                "enable": true, "totalGB": 128849018880, "expiryTime": 1795899600000,
                "subId": "...", "uuid": "...", "tgId": 0, "comment": "..." },
    "externalLinks": [],
    "inboundIds": [2, 4, 5],
    "tunnelAllowedIPs": null,
    "usedTraffic": null
  }
}
```

Клиент лежит **внутри `obj.client`**, не в `obj` — это обязательно к учёту при
разборе ответа.

**`client.id` приходит числом** (внутренний id записи в панели), а не строкой:
на этом ломался разбор любого реального профиля (`cannot unmarshal number into
Go struct field ClientConfig.client.id of type string`) — фикстуры с
`"id": "uuid-1"` этого не показывали. Идентичность клиента — `uuid`, не `id`;
`xui.ClientConfig` принимает оба представления через `UnmarshalJSON`.

Эндпоинт отдаёт **полный профиль авто-renew**, поэтому
`GET /clients/get/{email}` — единственный правильный способ прочитать
`trafficReset`/`trafficResetDay`; знать `inboundId` для этого не требуется.

## 3. Точные тексты ошибок

Отсутствующий инбаунд и отсутствующий клиент панель описывает одинаково:
`{"success":false,"msg":"Obtain (record not found)","obj":null}` (проверено на
живой панели v3.11.0 для `/inbounds/get/{id}` и `/clients/get/{email}`). Поэтому
операция разбора различает их по вызывающему: инбаундный путь отдаёт
`xui.ErrInboundNotFound`, клиентский — `xui.ErrClientNotFound`. Смешивать
нельзя: клиентский sentinel уходит в `vpn.ErrSubscriptionNotFound`, а на нём
`pending_update` переходит в `pending_add` — отсутствующий инбаунд выглядел бы
как исчезнувший клиент.

Проверено на живой панели 2026-10-31 (для несуществующего email) и по
исходникам панели.

| Операция | Условие | `msg` | HTTP |
|---|---|---|---|
| `del/{email}` | клиента нет | `Something went wrong (client "<email>" not found in any inbound or client record\n)` | 200 |
| `update/{email}` | клиента нет | `Something went wrong (record not found)` | 200 |
| `resetTraffic/{email}` | клиента нет | `Something went wrong (record not found)` | 200 |
| `get/{email}` | клиента нет | `Obtain (record not found)` | 200 |
| `traffic/{email}` | клиента нет | `success=true`, `obj=null`, `msg=""` | 200 |
| `add` | email занят | `email already in use: <email>` (из исходников панели) | 200 |
| `add` | subId занят | `subId already in use: <subId>` (из исходников панели) | 200 |

**Особый случай `traffic/{email}`:** панель отвечает `success=true` и `obj=null`,
а не `success=false`. Отсутствие клиента выражается пустым `obj`, поэтому
`xui.doGetClientTraffic` обязан трактовать `obj == null` как «клиента нет»
(`xui.ErrClientNotFound`) — иначе вызывающий получит nil-указатель или нули
трафика вместо ошибки.

**`get/{email}` — тот же класс ответа:** карточка отдаётся только при успехе
(`obj` — `gin.H`), поэтому `obj=null` при `success=true` означает «записи нет».
`xui.doGetClientByEmail` маппит это в `ErrClientNotFound`, а не в ошибку разбора:
иначе `SyncService` счёл бы пропавшего клиента инфраструктурным сбоем и не ушёл
бы в `pending_add`.

## 4. Особенности поведения панели

### 4.1. `add` идемпотентен при совпадающем subId

`ClientService.Create` (исходник панели v3.11.0) при уже существующем email:

- если `subId` **совпадает** — ошибки нет: панель переиспользует сохранённые
  `uuid`/`password`/`auth` и переписывает настройки клиента;
- если `subId` **отличается** — `email already in use: <email>`.

В **v3.13** поведение изменилось: если клиент с тем же email уже привязан к
запрошенному инбаунду, `add` возвращает `success=true`, но настройки не
переписывает (silent no-op). Поэтому `SyncService.processPendingAdd` после
`CreateSubscription` всегда вызывает `UpdateSubscription` с тем же provision:
это покрывает и silent no-op v3.13, и `ErrSubscriptionAlreadyExists` при
разошедшемся `subId`.

Бот всегда шлёт стабильный `subId` подписки, поэтому повторный `add` того же
клиента на той же ноде **не является ошибкой панели**. Ветка
`vpn.ErrSubscriptionAlreadyExists` в `SyncService.processPendingAdd` срабатывает
тогда, когда `subId` разошёлся (например, после ручной правки на панели) — и
это правильный сигнал «синхронизируй конфигурацию через update».

### 4.2. Профиль авто-renew и его нормализация

Панель валидирует и нормализует профиль (`client_crud.go`):

- `trafficReset` ∈ {`""`, `never`, `hourly`, `daily`, `weekly`, `monthly`};
  пустое значение нормализуется в `never`;
- `trafficResetDay` ∈ [0, 31], `resetDay` ∈ [0, 31], `resetMax` ≥ 0;
- недельное продление (`resetWeekday > 0`) несовместимо с `reset > 0` или
  `resetDay > 0`.

`GET /clients/traffic/{email}` **не отдаёт** `trafficReset` и
`trafficResetDay` (в ответе есть `reset`, `resetDay`, `resetMax`,
`resetWeekday`, но не `trafficReset*`). Панель не мержит профиль на записи,
поэтому `UpdateClient` всегда получает полный профиль: при плановой
синхронизации `SyncService` строит его из целевого плана, а операции,
сохраняющие текущий профиль (например, повторное включение после сброса
трафика), читают полную карточку через `GET /clients/get/{email}`.

### 4.3. Валидация на стороне панели

Панель отклоняет некорректные значения (`common.NewError`), а не чинит их:
пустой email, запрещённые символы в email/subId (`/`, `\`, пробелы, управляющие),
`resetMax < 0`, `trafficResetDay` вне [0, 31]. Ошибки приходят в `msg` с
HTTP 200 — поэтому панельный адаптер обязан разбирать `msg`, а не полагаться на
код ответа.

## 4.4. Скоупы API-токенов (v3.11.0)

Bearer-токены панели имеют скоуп: `admin` (по умолчанию, `gorm default:admin`),
`monitor`, `node-sync`, `node-admin`. Скоупы кроме `admin` режут запросы по
allowlist'у (`nodeSyncScopeAllow`/`monitorScopeAllow` в
`internal/web/controller/api.go`); путь вне allowlist'а → **HTTP 403** с
`msg: "this API token is not permitted to access this endpoint"`.

**В allowlist `node-sync` НЕ входят** `/clients/get/{email}` и
`/clients/traffic/{email}` — чтение карточки и трафика клиента на этих скоупах
невозможно. Бот читает профиль и трафик (группа B), поэтому:

- токен ноды в базе бота должен иметь скоуп `admin` (дефолт `NormalizeScope`);
  проверено живой пробой на v3.11.0: `clients/get` с токеном ноды отвечает 200;
- при смене скоупа на `node-sync`/`monitor` бот получит 403 на все операции с
  клиентами; адаптер классифицирует не-200 как `utils.ErrNon200Response`
  (не ретрабельный — раздел 5), синхронизация узла деградирует с Warn в логе.

## 4.5. `update` скоупится по `?inboundIds=`

`POST /clients/update/{email}` без query-параметра переписывает клиента **во
всех** привязанных инбаундах (`ClientService.UpdateByEmail` → `Update(...,
inboundFilter)`), а `flow` в теле запроса записывается в каждый
flow-допустимый инбаунд (`clientWithInboundFlow`). Поэтому вызов одной
flow-группы затирал бы `flow` соседних: группа с `flow=""` (ws/grpc/hysteria)
стирала бы `xtls-rprx-vision` с reality-инбаунда, и порядок групп (map) делал бы
результат недетерминированным.

Фильтр `?inboundIds=1,2` (`parseInboundIdsQuery` в
`internal/web/controller/client.go`) ограничивает запись перечисленными
инбаундами. В `openapi.json` v3.11.0 параметр не описан — он читается из
исходников контроллера. `xui.doUpdateClient` передаёт его всегда: без фильтра
корректно работала бы только одноinbound-нода.

## 4.6. `update` — полная замена строки клиента

Тело update — плоский объект клиента; панель **заменяет** строку, а не патчит
(официальное описание эндпоинта: «supply the full set of fields you want to
keep»). Практические следствия для бота:

- панель сама сохраняет `id`/`password`/`auth`/`secret` и `subId`, если они не
  переданы (`Update`: «Preserve existing credentials when the caller omits
  them») — поэтому бот их не дублирует, кроме собственных значений;
- всё остальное, что бот не передаёт, записывается нулевым значением:
  `limitHwid` (сброс лимита устройств), `group`, `adTag`, `keepAlive`,
  `security`, `reverse`, `clientHostRuleIds`. Явно отправляемые `limitIp=0` и
  `comment=""` тоже затирают ручные правки в панели. Это осознанная цена:
  профиль бота — владелец клиента, а чтение-склейка-запись на каждом sync
  стоила бы лишнего `GET /clients/get` и усложняла контракт. Правки админа в
  панели по клиентам бота переживают только следующий sync.

## 4.7. `del` удаляет строку трафика

`keepTraffic` в `POST /clients/del/{email}` — **необязательный** query
(`c.Query("keepTraffic") == "1"`); в `openapi.json` он помечен `required`, но
панель без него работает и считает значение нулём. Бот параметр не передаёт:
удаление клиента снимает и `xray_client_traffics`, поэтому повторная провизия
того же email начинается с нулевых счётчиков.

## 4.8. Flow решает панель, бот лишь повторяет её правило

С v3.11 поток (`flow`) — свойство пары «клиент × инбаунд»
(`client_inbounds.flow_override`), а не одно поле клиента: колонка `clients.flow`
для мульти-инбаунд клиентов устаревает, когда последним синкается инбаунд без
flow (issue #4792, `EffectiveFlow`). На записи панель сама снимает flow там, где
инбаунд его не поддерживает (`clientWithInboundFlow` + `inboundCanEnableTlsFlow`:
VLESS, `tcp` + `tls|reality`, либо включённое vless-шифрование).

Правило бота (`Inbound.GetRequiredFlow` по `streamSettings.network`) — приближение
к этому же правилу, и оно определяет только, в какую flow-группу попадёт
инбаунд; окончательное значение выставляет панель. Расхождение в одну сторону
безопасно (панель снимет лишний flow), в другую — бот отправит `""` на
flow-допустимый инбаунд, которого нет в списке (например, VLESS+xhttp с
включённым шифрованием). Таких инбаундов в проде нет; при появлении — сверять
список с `inboundCanEnableTlsFlow`.

## 4.9. `resetTraffic/{email}` включает клиента сам

`ResetTrafficByEmail` обнуляет up/down и, если клиент был выключен квотой,
включает его на каждом привязанном инбаунде (`reenablePlan` в
`inbound_traffic.go`). Бот этим не ограничивается: `reenableResetClients`
дополнительно отправляет `update` с `enable=true` для случаев, когда счётчик
обнулился помимо панельного эндпоинта (ручной сброс, авто-renew). Клиента,
у которого квота всё ещё превышена, воркер не включает — это чистая revenue-CTA.

## 5. Как это реализовано в боте

1. `xui.Client.GetClientByEmail(ctx, email) (*xui.ClientRecord, error)` читает
   `GET /panel/api/clients/get/{email}` и разбирает `obj.client` и
   `obj.inboundIds` (тип `xui.ClientRecord{Client ClientConfig; InboundIDs []int}`).
   Сканирования `settings` инбаунда больше нет; параметр `inboundID` из
   сигнатуры (`interfaces.XUIClientReader`) удалён.
2. Классификация ошибок панели живёт в одном месте — `internal/xui/classify.go`
   (функция `classifyFailure` + разбор конверта `parseEnvelope`), применяется
   на всех операциях add/update/del/resetTraffic/traffic/get и возвращает
   sentinel-ошибки `xui.ErrClientNotFound` и `xui.ErrClientAlreadyExists`.
   `internal/vpn` маппит sentinel'ы в `vpn.ErrSubscriptionNotFound` /
   `vpn.ErrSubscriptionAlreadyExists` (`mapPanelError` в `threex_ui.go`);
   proxman маппит статусы webhook напрямую, без строковой классификации.
3. Мёртвые sentinel-ошибки (`ErrUnauthorized`, `ErrForbidden`, `ErrBadRequest`,
   `ErrNotFound`, `ErrServerError`) из `internal/xui/errors.go` удалены.
   Sentinel не-200 ответа один: `utils.ErrNon200Response` (владелец —
   `internal/utils`; `internal/xui` импортирует utils, обратной зависимости
   нет). `utils.IsRetryable` возвращает для него `false` — не-200 не
   ретраится (решение о ретраях закреплено тестом).

## 6. Как читать профиль авто-renew

Профиль авто-renew (`reset`, `resetDay`, `resetMax`, `resetWeekday`,
`trafficReset`, `trafficResetDay`) отдаёт **только** `GET /clients/get/{email}`
(в `obj.client`, см. раздел 2.1).

`GET /clients/traffic/{email}` профиль **не отдаёт**: в `ClientTraffic` есть
`reset`, `resetDay`, `resetMax`, `resetWeekday`, но нет `trafficReset*`.
Правило чтения:

- `SyncService` при создании и обновлении клиента всегда передаёт профиль
  целевого плана целиком: при смене тарифа профиль панели не сохраняется;
- операции, которые должны сохранить текущий профиль (повторное включение
  после сброса трафика и т. п.), перечитывают его через
  `GET /clients/get/{email}` и передают в запрос целиком;
- пропуск профиля недопустим: панель не мержит профиль, отсутствующий
  `trafficReset` записывается как `never` (раздел 4.2), и периодический сброс
  трафика перестаёт срабатывать.

В коде это `xui.ClientRecord` и путь восстановления после сброса трафика
`SubscriptionService.reenableResetClients` (internal/service/
subscription_traffic_notifications.go): профиль — из `record.Client`,
inbound'ы для `UpdateClient` — из `record.InboundIDs` с фолбэком на
сконфигурированные inbound'ы узла, если панель вернула пустой список.

## 7. Как проверить контракт без доступа к панели

Контракт закреплён тестами `internal/xui` на фикстурах-ответах панели
(`httptest`), см. `internal/xui/client_test.go` (группа TestPanelContract_*). Живая панель нужна
только для перепроверки при обновлении панели.


---

*Конец документации по архитектуре.*
