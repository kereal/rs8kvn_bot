# Инструкции для AI-агентов

## Общие правила

- Отвечай на русском; при необходимости обновляй документацию и память.
- Выбирай подходящие skills и MCP-инструменты.
- Коммиты — Conventional Commits (`feat:`, `fix:`, `docs:` и т. п.), без автофутеров и `Co-Authored-By`.
- Shell-команды запускай через `rtk`.

## Память проекта (Hindsight)

Hindsight self-hosted: `localhost:8888`. Банк репозитория — `omp-rs8kvn_bot`, маппинг — `~/.hindsight/coding-agent.json`. Можно искать и записывать данные.

## Codebase Knowledge Graph

Проект: `home-kereal-rs8kvn_bot`. Индекс обновляется автоматически; не запускай `index_repository`.

- Структурные вопросы (вызовы, реализации, влияние изменений) — сначала codebase-memory-mcp; текст, SQL, конфиги и документация — grep/glob.
- Для анализа влияния используй `trace_path` с `include_tests=true`. Читай исходники для подтверждения результатов графа.
- Перед выводом об отсутствии вызовов проверь покрытие индекса через `check_index_coverage`; для неполно разобранных или неиндексируемых файлов используй текстовый поиск.
- При сомнениях проверяй свежесть через `index_status`; учитывай `has_more` и `next_cursor`.

## Документы вне работы

Не читать и не изменять:

- `bypass_clients_comparison.md`
- `bypass_research.md`
- `marketing_strategy.md`
- `nginx-xhttp-hysteria2-architecture.md`
- `task-bot-integration.md`

## Подписки и обработка ошибок

- Физически удалять подписки можно только через admin `/del` (`DeleteByID`) или при очистке истёкших анонимных trial. Остальные операции меняют статус или план.
- Каждый revoke проходит через `markRevokedSub` и `deprovisionSub` в `internal/service/subscription.go`: одного изменения статуса недостаточно для снятия VPN-доступа.
- Пользовательские операции возвращают ошибки. При provisioning ошибки DB-setup возвращаются вызывающему коду; внешняя `SyncSubscription` — best-effort с повтором воркером.
- При массовой деактивации частичные ошибки агрегируются и возвращаются вместе с результатом; аудит отзыва записывается сразу после смены статуса.
- Фоновые операции логируют ошибки по элементам и продолжают обработку; `SyncPendingNodes` возвращает агрегированную ошибку. Отмена контекста прерывает сканирование.
- Не используй panic для control flow. Оборачивай ошибки через `%w`; ожидаемые состояния проверяй через `errors.Is` / `errors.As`.
- Уведомления о трафике — best-effort; не включай клиента с исчерпанной квотой. Повторное включение допустимо после сброса счётчика ниже лимита.

## Журнал аудита

- Константы и конструкторы событий определяются в `internal/database/audit_log.go`; новая миграция для события не нужна.
- По умолчанию аудит best-effort. В платёжных транзакциях используй `InsertAuditLogInTx`; отдельный best-effort INSERT внутри SQLite-транзакции может вызвать deadlock.
- Одна мутация создаёт событие для каждой затронутой адресуемой сущности. Не логируй touches, per-item retry и пустые технические сканы.
- Retention не удаляет платёжные события: они нужны для защиты возвратов и расчёта выручки. Админский actor ID передаётся через `service.WithAuditAdmin`.
- Подробности — в `doc/audit-log.md`.

## Навигация в Telegram

Для QR и invite QR, открываемых отдельным сообщением: Open оставляет карточку под новым сообщением, Back удаляет только это сообщение и не отправляет карточку заново. Регрессия: `TestNavigation_OpenAndBack` в `internal/bot/repro_qr_test.go`.

## Xray JSON

- Никогда не генерируй `tlsSettings.allowInsecure`: используй `pinnedPeerCertSha256` и `verifyPeerCertByName`. Входные `pcs`/`pinSHA256`/`vcn` нормализуются в `serverConfig.PinSHA256`/`Vcn`. Share-ссылки и поля sing-box/Mihomo этим запретом не затронуты.
- Публичные VLESS/Trojan outbound без transport security пропускаются с Warn, остальные узлы продолжают конвертироваться; private IP и локальные домены допускаются. Ограничение относится только к Xray.
- Регрессии: `TestConvertSingleJSONToXray_NoAllowInsecure`, `TestConvertJSONConfigsToXray_PlaintextQuarantine`.

## Админ-панель

- Контракт маршрутов, DTO и guard'ов — `doc/adr/0002-admin-panel-contract.md` и `doc/specs/admin/`.
- SQL к доменным таблицам из `admin` запрещён: доступ — через `internal/database/*_admin.go`. Мутации проходят через `internal/service`, аудит — с `actor_type=admin`. В панели запрещены `tgbotapi`, отправка сообщений и второй воркер рассылок.
- Выручка — gross/refund/net по валютам; возвраты читаются из `audit_log` и не удаляются retention.
- После правок `admin/src/**` выполни `cd admin && npm run build`: `admin/dist` коммитится и встраивается в бинарь. Для ручной проверки доступен `go run ./tools/adminserve`.
- Во view используй `onMount(load)`; сохраняй ключ маршрута в `App.svelte`. `bind:value` у числового input возвращает число; секреты не возвращаются в GET.
