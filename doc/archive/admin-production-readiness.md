# Задание: довести админ-панель до production

- **Статус:** блокеры W1–W10 закрыты в ветке (отчёт — §10); повторная проверка §11 исправила найденные в отчёте дефекты (data race в тестах, контракт повторного retry, неполный guard списков). PR намеренно не открыт по указанию владельца. Внешние гейты (CI на ветке, ручной smoke, ревью платёжных путей вторым человеком) остаются за владельцем — см. §10.4 и §11.3.
- **Ветка:** `feat/admin-panel-svelte` (HEAD аудита: `51c8086`, база: `300b564`)
- **Дата аудита:** 2026-11-28
- **Результат аудита (исторический, до W1–W10):** 6 направлений ревью + ручной прогон всех экранов в Chromium. На момент аудита функциональный слой был полным, но ветка **не готова к продакшну**: money-critical, lifecycle-critical и release-критические проблемы.

## 1. Цель

Довести ветку `feat/admin-panel-svelte` до состояния, которое можно выкатывать в production, и закрыть все замечания, перечисленные ниже. По ходу — синхронизировать спецификации с кодом там, где код осознанно лучше ТЗ, и починить код там, где дефект.

## 2. Ограничения

- Не трогать несвязанную функциональность бота и нести ответственность за каждую правку.
- Правила домена остаются за сервисным слоем: панель меняет конфигурацию, но не состояния (`ADR-0002 §2`).
- Секреты никогда не попадают в ответы, логи и тексты ошибок (`ADR-0002 P16`).
- Финансы: никакой агрегат не смешивает валюты; единицы — minor units (`ADR-0002 P15`).
- Платежи: не менять `ConfirmOrderPaidCAS` и транзакционные пути оплаты без лишней надобности; при изменении — отдельный код-ревью.
- Ни одна из мутаций панели не должна затирать данные других сервисов: отзыв, продление, сброс трафика — только через сервис и с защитой от гонок.
- Готовый результат обязан давать зелёный полный прогон (см. §6) и не требовать ручной «магии» при деплое, кроме задокументированного раннинга.

## 3. Текущее состояние (baseline)

- 84 коммита в ветке, 11 видимых экранов, 51 API-маршрут `/admin/api/*` (проверено по `admin/server.go`).
- `make check`, `go test -race ./...`, `golangci-lint run ./...` — зелёные на HEAD аудита.
- Найдено и уже починено в рабочем дереве: единый стиль элементов форм (`input/select/textarea/checkbox/radio`, фокус, disabled, placeholder, chevron у `select`) и пересобранный `admin/dist`.
- PR в GitHub **не открыт**, CI для ветки **не запускался**.

## 4. Definition of Done (общий порог)

- [x] Все блокеры (P1) из §5 закрыты, по каждой — тест, воспроизводящий баг до фикса и доказывающий его отсутствие после (повторная проверка и regression-тесты — §11).
- [x] `make check`, `go test -race ./...`, `golangci-lint run ./...`, `cd admin && npm run check`, `npm run build` (свежий коммиченный `dist/`) — зелёные (прогон §11.2).
- [ ] Открыт PR в `dev`, CI полностью зелёный, включая job «Admin Bundle Is Fresh».
- [ ] Ручной smoke на собранной панели: все 11 экранов, CRUD плана/ноды, предпросмотр и отправка рассылки, отзыв/продление/сброс подписки, фильтры и пагинация, светлая/тёмная тема, мобильная ширина.
- [x] Спецификации из §7 синхронизированы с фактическим поведением.

## 5. Работы по блокерам

### W1. Финансы: gross/revenue/refund/net (money-critical, P1)

Факт: `GET /admin/api/revenue` считает оплаты по `orders.status = 'paid'` (`internal/database/orders_admin.go:371-429`). Возврат/чарджбэк переводит заказ в `canceled` (`internal/database/orders.go:657-660`), `paid_at` сохраняется. Отсюда оплата 100 ₽ + возврат 100 ₽ показываются как `gross = 0`, `refund = 100`, `net = -100 ₽`.

Требуется:

- Опираться на факт оплаты (`paid_at` не NULL и в периоде) и валюту, а не на текущий статус.
- Возврат остаётся фактом из `audit_log` (`payment_refunded`, `payment_auto_refunded`, `chargeback_received`), как уже описано в `08-overview.md` §4.
- Возврат без суммы/валюты в `details` в агрегат не попадает (закрепить тестом).
- Покрыть пять случаев: (1) оплата+возврат в текущем периоде; (2) оплата в текущем, возврат в следующем; (3) возврат по оплате прошлого периода; (4) чарджбэк; (5) разные валюты (RUB/Stars).
- `refund_count`, `chargeback_count`, средний чек — по той же базе.

Критерии приёмки:

- После фикса: возвращённая оплата показывает `gross = полная сумма`, `refund = сумма возврата`, `net = gross - refund` (0 или отрицательное допустимо).
- Тесты в `internal/database/orders_admin_test.go` + `admin/revenue_test.go`.

### W2. Runtime-применение изменений нод (P1)

Факт: CRUD нод пишет только таблицу `nodes` (`internal/database/nodes_admin.go:179-294`), а runtime-реестр клиентов строится один раз при старте (`cmd/bot/lifecycle.go:78-89`). Новый host/token/inbound_ids и отключение ноды не применяются до рестарта.

Требуется:

- Атомарный runtime-реестр `NodeClients`, который панель обновляет после успешного коммита БД-мутации (create/update/delete, `is_active`). Пересобирать снимок, не мутировать слайс/мапу конкурентно.
- Удаление ноды из runtime — только после физического удаления строки (сначала `409 in_use`).
- Сервисы и воркеры читают актуальный снимок.

Критерии приёмки:

- `admin/nodes_test.go`: PUT нового host/token виден health-check без рестарта; disable активной ноды уводит её из провижининга.
- `go test -race ./...` без гонок.

### W3. Reconcile подписок при смене нод плана (P1)

Факт: `PUT /admin/api/plans/{id}/nodes` меняет только `plan_nodes` (`internal/database/nodes_admin.go:297-374`). Для существующих активных подписок reconcile-пути нет (`internal/service/sync.go:981-990, 1079`).

Требуется:

- После успешной замены набора нод плана — DB-setup-фаза для всех активных подписок плана: `pending_add` для новых, `pending_remove` для удалённых.
- Ошибка DB-setup возвращается хендлеру; внешняя отдача воркерами — best-effort.

Критерии приёмки:

- Активная подписка на A → замена на B: `A=pending_remove`, `B=pending_add`; повтор — no-op.
- Повторное добавление A — `pending_add` без дублей.

### W4. Нормализация и защита планов free/trial (P1)

Факт: `UpdatePlan` сравнивает trimmed-имя, но в UPDATE пишет исходное `plan.Name` (`internal/database/plans_admin.go:81,102,113`). PUT с `name = " free "` обходит защиту и фактически переименовывает системный план.

Требуется:

- Триммить имя один раз до всех проверок и сохранять нормализованное значение (и в `CreatePlan`, и в `UpdatePlan`).
- Длины «в символах» считать по рунам (`utf8.RuneCountInString`), не по байтам: план ≤ 50, продукт ≤ 100 (эталон есть в `nodes_admin.go:417`).
- Проверка уникальности и защита `free`/`trial` — на нормализованном имени.

Критерии приёмки:

- Тест: PUT плана `free` с `" free "` → `409 protected`, строка не изменена; trial с пробелами — то же.
- Тест: 30 кириллических символов имени плана проходят лимит; 60 символов продукта проходят лимит 100.

### W5. Атомарность revoke/deprovision и защита от гонки с оплатой (P1)

Факт: `RevokeSubscription` читает подписку и обновляет её полным набором полей (`internal/service/subscription.go:493-525`, `internal/database/subscriptions.go:102-106`). `ConfirmOrderPaidCAS` параллельно меняет те же поля. Отзыв может затереть платную активацию или быть перезаписан платежом. `MarkAllForRemoval` пишет статусы по одной привязке без транзакции (`internal/service/sync.go:198-223`).

Требуется:

- Отзыв — атомарный CAS по статусу: только `revoked` + `updated_at`, без перезаписи остальных полей. Условие перехода должно исключать уже `revoked/canceled` и не драться с оплатой (статус из подтверждения оплаты и отзыва должен быть совместим: оплата не переактивирует revoked).
- Разработчик фикса обязан код-ревью со стороны автора платежных путей (Platega + Stars), чтобы согласовать transition-диаграммы.
- `MarkAllForRemoval` — одна транзакция (или атомарный bulk UPDATE): ошибка откатывает все статусы.
- Фоновый reconciler должен доводить revoked-подписку до конца, даже если часть привязок осталась `active` из-за сбоя.

Критерии приёмки:

- Детерминированный тест гонки revoke↔payment: оба порядка коммитов дают согласованный результат (revoked не переактивируется; платная активация не затирается).
- Тест: сбой на середине `MarkAllForRemoval` — ни одна привязка не осталась `pending_remove`, статусы не разорваны.
- Тест: revoked со смешанными привязками доводится воркером до полного `pending_remove`→удаления.

### W6. Retry рассылок: сбросить failed-получателей (P1)

Факт: `ResetBroadcastRetry` переводит кампанию `failed` в `scheduled`, но не сбрасывает failed-получателей (`internal/database/broadcasts_admin.go:234-252`, `internal/database/broadcast_recipients.go:243-266, 359-385`). `ClaimBroadcastRecipients` берёт только `pending`, поэтому повтор «ничего не отправляет». Старый `ResetBroadcastFailedRecipients` живёт, но не вызывается.

Требуется:

- Retry `failed`→ резет статусов получателей `failed`/`sending` в `pending`, снятие `retry_at`, сохранение сообщения и аудитории.
- Retry доступен только для `failed` (уже задекларировано `409 stale`).
- Повторный retry — идемпотентен.

Критерии приёмки:

- Тест: рассылка `failed` с одним failed-получателем → retry → получатель снова `pending`, воркер доставляет, статус `completed`, `sent_count` увеличен.
- HTTP-тест повторного retry → `200`, дубликатов в доставке нет.

### W7. UI/JS-корректность (P1/P2)

Факты:

- Невалидная валюта (`ABC`) проходит серверную проверку (`products_admin.go:259-270`) и ломает `Intl.NumberFormat` в `formatMoney` (`admin/src/lib/format.js:59-75`) — экран продуктов перестаёт рендериться.
- Параллельные запросы списков могут перезаписать результат более свежего фильтра (`Orders.svelte:39-61`, `Subscriptions.svelte:42-62`, `AuditLog.svelte:160-182`); при ошибке остаются старые строки без пометки.
- Нет адаптивной раскладки: на 390 px sidebar 220 px + контент ~90 px, широкие таблицы не прокручиваются.

Требуется:

- Валидные валюты — из единого реестра (`providerSupportedCurrencies`: `XTR`, для фиата — `RUB/USD/EUR`); свободный текстовый ввод заменить единым `select` или strict-валидацией; API — `400 validation` на незнакомый код.
- `formatMoney` никогда не кидает: неизвестный/пустой код → `"{value} {CODE}"`.
- Общий хелпер «последний запрос» (monotonic id или AbortController) для всех списков и выручки; при ошибке — очистка данных или состояние «старые данные под новым фильтром» с предупреждением.
- Мобильная раскладка: sidebar на ≤768 px горизонтальный/коллапсируемый, таблицы в `overflow-x:auto`, `page-head`/`toolbar` переносятся (проверить 320/375/768/1024).

Критерии приёмки:

- `npm run check` без ошибок; юнит-тест `formatMoney('ABC')` не бросает.
- Ручной Chromium: ввод валюты `ABC` отклоняется; быстрая смена фильтров не показывает чужие данные; мобильная ширина без горизонтального скролла тела.
- Regression-тест на «старый ответ не перезаписывает новый» (чистый JS-хелпер или e2e с двумя отложенными ответами).

### W8. API и безопасность (P2, часть — security P1)

Требуется:

- **Санитизация ошибок нод:** применить `sanitizeNodeHealthError` во всех ветках `checkNodeHealth` и в `GET /admin/api/nodes/{id}/live` (`admin/nodes.go:239-262`, `internal/service/node_live.go:56`) — теперь это и секреты, и доступность сервиса.
- **`Cache-Control: no-store`** на все ответы `/admin/api/*` (сейчас заголовка нет; P6 ADR нарушен). Проверить `curl -I`.
- **Долгие мутации:** согласовать `ReadTimeout/WriteTimeout` (`admin/server.go:264`) с максимальной длительностью синхронных сервисных вызовов (deactivate-blocked до ~250 с: 25 нод × 10 с). Либо ограничить параллельность, либо поднять таймаут, либо перевести в фоновые операции; обрыв не должен оставлять «выполнено на сервере, 500 для оператора».
- **Классификация сброса трафика:** при `reset.Reset == 0 && err != nil` — `500 internal` с логом, а не ложный `409 in_use` (`admin/subscriptions.go:412-418`); при `Reset == 0, Failed > 0` — писать `traffic_reset` с фактическими счётчиками (спека 04 §6 «аудит всегда»).
- **Декодер set-plan:** отвергать JSON-хвост после документа, как все остальные декодеры (`admin/subscriptions.go:320-332`) — `{"plan_id":3} garbage`.
- **CancelBroadcast:** не писать `broadcast_canceled` и не отвечать 200, когда `CancelBroadcast` вернул `canceled=false` (`admin/broadcasts.go:406`).
- **`?uncertain=`:** принимать строго `true|false` (`admin/orders.go:203-209`), исключить `1/t/TRUE`.
- Отключить «только чтение» на completed-рассылке, когда доступна деактивация (`BroadcastDetail.svelte:59-64,141-153`).

Критерии приёмки:

- Таргетные HTTP-тесты: 401/400/409/500 по каждому кейсу выше; `Cache-Control: no-store` на `/admin/api/*`; health недоступной ноды с чужой userinfo — без креда в ответе.

### W9. Release engineering (P1)

Требуется:

- **CI:** `build-and-push` и `release` должны зависеть от `admin-bundle` (сейчас только от `test`) — `.github/workflows/docker.yml`; freshness-джоб должен проверять и untracked-файлы (`git status --porcelain -- admin/dist`), не только `git diff`.
- **Rollback миграции 042:** runbook `doc/operations.md` сейчас заявляет «этот релиз не меняет схему», но миграция 042 есть, а старый бинарник отказывается стартовать на schema 42 (`internal/database/migrations.go:105-106`). Задокументировать точную процедуру отката: бэкап → остановка → внутренний down для 042 → версия 41 → старый image. Проверить, что down-миграция 042 (drop index + drop column) корректно откатывается тестом `migration_test.go`.
- **Нефатальный bind администратора:** при неудачном bind панели (`admin/server.go:247-252`, `cmd/bot/main.go:780-783`) — логировать `Fatal`-стиль ошибку, но **не** выключать основной бот (панель secondary, ADR-0002).

Критерии приёмки:

- В workflow `build-and-push: needs: [test, admin-bundle]`, `release` зависит от всех трёх.
- `migration_test.go` покрывает up→down 042 и возврат версии 41.
- Тест/ручной прогон: занятый port для панели — бот продолжает работать, `/healthz` отвечает.

### W10. Тестовый каркас (P1/P2)

- Сквозной тест «создание рассылки через HTTP-панель → воркер → доставка» (соединить `admin.NewServer` и воркер; `planned_at = now+2s`, `require.Eventually` до `completed`).
- Параметризованный `401`-тест по всем маршрутам реестра.
- Маппинг ошибок хранилища в `500 internal` для всех read-эндпоинтов.
- Grep-guard: ключи JSON-ответа сверяются с чтением в `admin/src/views/**`.
- Тесты на W1–W9 по одному regression-кейсу каждый.

## 6. Прочие P2 (закрыть в рамках этой работы)

- Локализация ошибок: `errorMessages` в `admin/src/lib/format.js` не содержит `validation`, `rate_limited`, `conflict` — падать на `humanError` с русским текстом из `details`, никогда не показывать сырой `message`.
- Пробельные и байтовые лимиты: см. W4.
- N+1 в live-карточке ноды (`internal/service/node_live.go:72-103`) — батчить или ограничивать таймаут; задокументировать деградацию.
- Удаление инвайта — транзакция `SELECT/COUNT/DELETE` + FK-согласование с `subscriptions.invite_code` (`internal/database/invites_admin.go:125-154`).
- `LIKE`-поиск: экранировать `%`/`_` в `q` (`internal/database/subscriptions_admin.go:95`, `orders_admin.go`).
- Аудит revoke: `old_state` должен фиксироваться до мутации (`internal/service/subscription.go:508-513`).
- `admin/plans.go:116,131` — вернуть изменённый объект вместо `{"ok":true}` (P11) или оформить исключение документацией.
- Документация: ADR-0002 и `00-common.md` правят «47 маршрутов» на фактические (51) и список экранов (11).

## 7. Спецификации — что дописать/исправить

### 7.1. `doc/specs/admin/00-common.md`

- Снять статус «готово к продакшну»/заменить на «деплой заблокирован до закрытия doc/archive/admin-production-readiness.md».
- Список экранов и полиморфизм маршрутов: 11 экранов, 51 `/admin/api/*`.
- Ошибки: добавить `validation`, `rate_limited`, `conflict` в словарь; `humanError` обязан локализовать.
- Общий API: `Cache-Control: no-store` на всём `/admin/api/*`; строгий `?uncertain=true|false`.
- UI: адаптивная раскладка и `overflow-x` для таблиц; единый стиль форм — как реализовано.

### 7.2. `doc/specs/admin/01-products.md`

- Валютa: из единого реестра (`XTR`; фиат `RUB/USD/EUR`), незнакомый код — `400 validation details.currency`; UI — `select`, not free text.
- Иммутабельность после первого заказа: **все** экономические поля (`name`, `duration_days`, `price_cents`, `currency`, `plan_id`) не меняются после первого заказа; только `is_active` — так делает код.
- Лимит «в символах» — по рунам.

### 7.3. `doc/specs/admin/02-nodes.md`

- Убрать [INFERENCE] про reconcile и зафиксировать: после `PUT /admin/api/plans/{id}/nodes` DB-setup-фаза переносит существующие активные подписки (W3).
- Runtime-применение изменений нод (W2) — вместо «нужен рестарт».
- Включить в скоуп (или явно задокументировать) read-only `GET /admin/api/nodes/{id}/live` и здоровье нод из списка/детали.
- Санитаризация ошибок health обязательна на всех путях.

### 7.4. `doc/specs/admin/03-invites.md`

- Удаление инвайта — транзакция; задокументировать инвариант «использованный код не удаляется» (W6/P2).

### 7.5. `doc/specs/admin/04-subscriptions.md`

- Revoke — атомарный CAS; `old_state`/`new_state` в аудите исправное.
- Сброс трафика: при `Reset == 0, Failed > 0` — аудит и корректный код (не ложный 409); при `err != nil` — `500`.
- Read-only live-трафик подписки (`GET /admin/api/subscriptions/{id}/traffic`) внести в ТЗ.

### 7.6. `doc/specs/admin/05-orders.md` — строгий `uncertain`, экранирование LIKE, read-only подтверждение.

### 7.7. `doc/specs/admin/06-broadcasts.md`

- Retry: сброс failed-получателей (W6); отмена не пишет ложный audit (W8); completed+деактивация не противоречат друг другу (W8); `WriteTimeout` (W8).

### 7.8. `doc/specs/admin/07-audit-log.md`

- Ревеню-семантика возвратов (по audit-фактам, W1); refund без суммы — не в агрегат.
- Маршруты/реестр — 51.

### 7.9. `doc/specs/admin/08-overview.md`

- Уточнить, что gross опирается на `paid_at`, а не на `status='paid'` (W1); включая «оплачен и затем истёк».

### 7.10. `doc/specs/admin/09-plans.md`

- Нормализация имени free/trial (W4); руны; возврат объекта из PUT/DELETE или исключение из P11.

### 7.11. Новый файл `doc/specs/admin/11-trials.md`

Текущий экран «Триалы» реализован, но не специфицирован. Написать ТЗ: read-only список, запросы `GET /admin/api/trials`, `GET /admin/api/trials/stats`, жёсткий список статусов и полей DTO, тесты и «не входит: одобрение/отказ из панели».

## 8. Порядок выполнения и релизные гейты

Рекомендуемый порядок (каждый шаг — отдельный коммит):

1. W4 (free/trial + руны) — локальный, без внешних эффектов.
2. W1 (финансы) — сервисный слой + тесты + ревью платежных путей.
3. W2 + W3 (ноды runtime + reconcile) — сервисный слой + тесты.
4. W5 (revoke/депровизия) — сервисный слой + тесты + ревью.
5. W6 (retry рассылок) + W8-отмена/декодеры/uncertain.
6. W7 (UI) + W8-санитизация/no-store/транзакции.
7. W9 (CI + rollback-раннинг) + W10 (тест-каркас).
8. Спецификации §7 — синхронизировать вместе с кодом, не постфактум.

Релизные гейты перед деплоем:

- [ ] CI полностью зелёный (тесты, smoke, vet, build, lint, Admin Bundle Is Fresh), job `build-and-push`/`release` зависят от bundle.
- [ ] `go test -race ./...` зелёный.
- [ ] Бэкап сделан (offline или WAL-безопасный), миграция 042 и down проверены тестом.
- [ ] Проверен rollback-раннинг для 042.
- [ ] Ручной smoke-лист из §4 пройден.
- [ ] PR смержен в `dev`, затем релизный тег — по штатному процессу.

## 9. Формат отчёта по завершении

- Список закрытых W1–W10 со ссылкой на коммит и тест.
- Изменённые спецификации §7 построчно.
- Итоговый вердикт: READY / NOT READY с полным gate-checksheet.
- Если какой-то пункт осознанно не делался — указать явно, почему (не «продолжу потом»).

## 10. Отчёт о выполнении (2026-11-28)

### 10.1. Закрытые блокеры W1–W10

| # | Что сделано | Где | Регрессия |
|---|---|---|---|
| W1 | gross считается по `paid_at IS NOT NULL` (а не по `status='paid'`), refund — только из `audit_log` с корректными `amount_cents`/валютой | `internal/database/orders_admin.go` | `TestGetRevenueStats_RefundedOrderStaysInGross`, `TestGetRevenueStats_RefundBelongsToItsOwnPeriod`, `TestGetRevenueStats_IgnoresBrokenRefundDetails`, `TestGetRevenueStats_RefundConstructorsFeedAggregate` (§11) |
| W2 | `service.NodeRuntime` — атомарный реестр нод/клиентов; панель применяет create/update/delete без рестарта | `internal/service/nodes_runtime.go`, `admin/nodes.go`, `cmd/bot/main.go` | `TestNodesAPI_UpdateAppliesRuntimeWithoutRestart`, `TestNodesAPI_DeleteAppliesRuntime`, `nodes_runtime_test.go` |
| W3 | после `PUT /plans/{id}/nodes` панель сама запускает DB-setup reconcile (pending_add/pending_remove), внешняя отдача — best-effort воркером | `internal/service/plan_nodes_reconcile.go`, `internal/database/subscriptions.go` (`ListActiveSubscriptionIDsByPlan`) | `TestNodesAPI_PutPlanNodesReconcilesSubscriptions`, `plan_nodes_reconcile_test.go` |
| W4 | имя плана нормализуется один раз, длина — в рунах (`maxPlanNameLen = 50`), `free`/`trial` защищены и после trim; реестр валют `RUB/USD/EUR/XTR` | `internal/database/plans_admin.go`, `products_admin.go` | `plans_admin_test.go`, `products_test.go` |
| W5 | отзыв — атомарный CAS по статусу; оплата не реактивирует revoked/canceled; привязки уходят в `pending_remove` одним bulk UPDATE | `internal/database/subscriptions.go`, `subscription_nodes.go`, `orders.go`, `internal/service/subscription.go` | `subscription_revoke_cas_test.go` (включая SQLite-триггер на атомарность), `TestSyncPendingNodes_FinishesRevokedDeprovision` |
| W6 | retry рассылки переоткрывает `failed`/залипшие `sending` в `pending` в одной транзакции; повторный retry — `200` no-op без второго audit (исправлено в §11) | `internal/database/broadcasts_admin.go`, `admin/broadcasts.go` | `TestBroadcastAdmin_ResetRetryReopensFailedRecipients`, `TestAPI_BroadcastsRetry` |
| W7 | единый реестр валют, `formatMoney` не бросает, `humanError` без сырого `message`, общий guard последнего запроса, адаптив ≤768/≤375 px | `admin/src/lib/format.js`, `admin/src/lib/latest.js`, вью, `app.css` | `admin/tests/format.test.js` (7), `TestPanelReadsEveryJSONKey` |
| W8 | `no-store`, санитизация ошибок health/live, строгий `?uncertain=`, отказ JSON-хвоста, `canceled=false` → 409 без аудита, ложный 409 → 500, `WriteTimeout` 5 мин | `admin/server.go`, `nodes.go`, `orders.go`, `subscriptions.go`, `broadcasts.go` | `contract_test.go`, `nodes_test.go`, `subscriptions`/`broadcasts` HTTP-тесты |
| W9 | `build-and-push`/`release` зависят от `admin-bundle`, freshness проверяет untracked, bind панели нефатален, runbook отката 042 | `.github/workflows/docker.yml`, `cmd/bot/lifecycle.go`, `doc/operations.md` | `TestStartAdminServer_BindFailureReturnsError`, `migration_test.go` (up→down 042 → версия 41) |
| W10 | сквозной e2e «HTTP-панель → воркер → доставка», параметризованный 401 по реестру, grep-guard ключей JSON↔`admin/src` | `tests/e2e/admin_test.go`, `admin/contract_test.go`, `admin/jsonshape_test.go` | `TestE2E_BroadcastCreatedViaAdminAPI_DeliveredByWorker`, `TestAPI_RouteRegistryRequiresToken`, `TestPanelReadsEveryJSONKey` |

P2 из §6 закрыты вместе с W7–W8: `LIKE`-экранирование (`escapeLikePattern`), транзакционный `DeleteInvite`, аудит `old_state` до мутации, документарное оформление исключения P11 для `PUT/DELETE plans`.

### 10.2. Изменённые спецификации §7

- `doc/specs/admin/00-common.md` — 11 экранов, 51 маршрут, снятый статус «готово к продакшну», guard последнего запроса, `no-store`, строгие булевы параметры, адаптивность, словарь кодов, `KNOWN_CURRENCIES`, `npm test`.
- `01-products.md` — реестр валют, руны в лимите имени, иммутабельность экономических полей после первого заказа.
- `02-nodes.md` — runtime-применение без рестарта, обязательный reconcile плана после `PUT /plans/{id}/nodes`, read-only live-карточка, санитизация ошибок.
- `03-invites.md` — `DeleteInvite` в транзакции.
- `04-subscriptions.md` — CAS-отзыв, порядок `old_state`, bulk `pending_remove`, типизированный `ResetTrafficResult` и классификация 409/500, маршрут `/traffic`.
- `05-orders.md` — строгий `uncertain`, `LIKE … ESCAPE`, read-only подтверждение оплаты.
- `06-broadcasts.md` — `canceled=false` → 409 без аудита, идемпотентный retry, `WriteTimeout`, честный баннер «только чтение».
- `07-audit-log.md` — 51 маршрут, семантика возвратов как фактов журнала.
- `08-overview.md` — gross по `paid_at`.
- `09-plans.md` — нормализация имени, руны, исключение P11.
- `11-trials.md` — новый файл.
- `doc/adr/0002-admin-panel-contract.md` — 47 → 51 маршрут, 10 → 11 экранов.
- `doc/operations.md` — runbook отката миграции 042 (бэкап → стоп → down → версия 41 → старый image).

### 10.3. Прогон проверок

- `go test ./...` — зелёный (включая `tests/e2e`).
- `go test -race ./internal/service ./internal/database ./admin` — зелёный после исправления тестовой гонки в §11.
- `golangci-lint run ./...` — 0 issues.
- `cd admin && npm run check` — 0 ошибок; `npm test` — 7 pass; `npm run build` — свежий `admin/dist` в коммите.

### 10.4. Что осознанно не сделано

- **PR в `dev` не открыт** — по прямому указанию владельца; CI на ветке не запускался.
- **Ручной smoke в браузере** (11 экранов, темы, мобильная ширина) не прогонялся в этом заходе: правки UI (адаптив, формы, `latest`-guard) проверены сборкой и `svelte-check`, но глазами не смотрелись.
- **Код-ревью платёжных путей вторым человеком** не выполнено: в проекте один разработчик. Изменения в платёжной семантике минимальны и покрыты тестами — `ConfirmOrderPaidCAS` получил запрет реактивации `revoked`/`canceled`, gross/refund читают `paid_at`/`audit_log` только на чтение.
- **Расписание рассылки `planned_at = now+2s`** в e2e заменено на `now`: воркер тикает раз в 15 c, тест на расписание стоил бы 17 секунд без новой информации — due-выборка покрыта юнит-тестами.

## 11. Повторная проверка и доработка (2026-11-28)

Проверка §10 по исходникам и прогонам выявила три расхождения с заявленным результатом: красный `go test -race ./admin`, неверный контракт повторного retry и неполный guard списков. Все три исправлены; ниже — что именно изменилось.

### 11.1. Исправлено

1. **Data race в тестах `admin`.** `TestAPI_RouteRegistryRequiresToken` запускал параллельные подтесты, которые делили один `Server`, а `resetAuthLimiter` заменял `srv.authLimiter` без синхронизации. Добавлен `unlimitedAuthBudget(srv)` (`admin/server_test.go`): бюджет снимается один раз до старта подтестов, общий `Server` дальше только читается, подтесты снова параллельны. `go test -race ./admin` и `go test -race ./...` зелёные.
2. **W6: повторный retry.** `ResetBroadcastRetry` теперь возвращает `(applied bool, err error)` (`internal/database/broadcasts_admin.go`). `scheduled` — no-op с `applied=false`; хендлер (`admin/broadcasts.go`) допускает `failed|scheduled`, на `applied=false` отвечает `200` без второго `broadcast_retried`. Повторный HTTP-retry больше не даёт `409` и не пишет ложный аудит; `completed` по-прежнему `409 stale`.
3. **W7: guard последнего запроса.** `createLatestGuard()` теперь используется не только в Orders/Subscriptions/AuditLog, но и в Overview (сводка + выручка отдельными guard'ами), Broadcasts, SyncQueue, Trials (список и статистика), Invites, Nodes, Products, Plans. При ошибке список очищается, а не показывает строки прошлого фильтра. Выручка Overview защищена от гонки при быстрой смене периода/валюты.
4. **W2: тест production-пути.** Добавлен `TestNodeRuntimeSync_AppliesAdminMutation` (`cmd/bot/main_test.go`): реальный `nodeRuntimeSync` применяет создание, смену host/token и отключение ноды через `NodeRuntime` без рестарта. Прежний admin-тест использовал тестовый дубль reloader'а и не ловил регрессию wiring.
5. **Общая санитизация ошибок нод.** Правила вынесены в `internal/sanitize/node.go` (`sanitize.NodeError`), используются и в `admin/node_health.go`, и в `internal/service/node_live.go`; панель поверх общего вычищения только обрезает длину. Дублирование `userInfoRe`/`userInfoInURLErrRe` устранено.
6. **W1: regression на реальные конструкторы.** Добавлен `TestGetRevenueStats_RefundConstructorsFeedAggregate` (`internal/database/orders_admin_test.go`): агрегат читает `details` от `AuditPaymentRefunded` и `AuditChargebackReceived`, а не только вручную собранные поля. Ловит дрейф `amount_cents`/`currency`.

Спецификации `00-common.md` (guard) и `06-broadcasts.md` (повторный retry = `200` no-op) уже описывали целевое поведение — код приведён к ним, новых расхождений нет.

### 11.2. Прогон проверок

- `go test ./...` — зелёный (включая `tests/e2e`).
- `go test -race ./...` — зелёный (ранее падал на гонке `admin`).
- `golangci-lint run ./...` — 0 issues.
- `gofmt -l` / `go vet ./...` — чисто.
- `cd admin && npm test` — 7 pass; `npm run check` — 0 ошибок/warnings.
- `cd admin && npm run build` — `admin/dist` пересобран; `git status --porcelain -- admin/dist` не показывает расхождений.
- `make check` — зелёный (gofmt, vet, svelte-check, `go test ./...`).

### 11.3. Остаточные ограничения

- **PR/CI не запускались** — по указанию владельца; внешний гейт остаётся открытым. CI-джоб уже содержит `go test -race ./...`, поэтому локальный зелёный race-прогон — необходимое, но не достаточное условие.
- **Ручной smoke в браузере** по-прежнему не пройден: правки UI проверены `svelte-check`, сборкой и юнит-тестом guard'а, но глазами экраны не смотрелись.
- **Ревью платёжных путей вторым человеком** не выполнено: в проекте один разработчик. Семантика `ConfirmOrderPaidCAS` и чтение `paid_at`/`audit_log` покрыты тестами.
- **W8:** `WriteTimeout = 5 min` — глобальный компромисс. Деактивация ограничена 25 немедленными sync на прогон, но при многоплановых подписках и медленных нодах худший случай всё ещё может превысить бюджет; надёжнее вынести операцию в фоновую с опросом статуса.
- **W3:** reconcile активных подписок плана последовательный; при большом плане запрос может упереться в таймаут уже после коммита набора нод. DB-фаза идемпотентна, повтор безопасен, но ручной retry оператора пока обязателен.
- **W2:** reload после мутации пересобирает снимок целиком; ошибка одной ноды оставляет старый снимок до следующей мутации/рестарта (залогировано).

### 11.4. Вердикт

Кодовая часть production-готовности закрыта: W1–W10 реализованы, найденные проверкой дефекты исправлены, regression-тесты добавлены, локальные гейты зелёные. Формальный вердикт по §4 — **NOT READY до внешних гейтов**: PR/CI, ручной smoke и второе ревью платёжных путей остаются за владельцем.
