# 06 — Рассылки

## 1. Цель и границы

Экран готовит и контролирует рассылки: черновик, расписание, аудитория,
прогресс доставки, отмена, повтор неудачной.

**Управление рассылками переезжает в панель целиком.** После этого экрана в
боте не остаётся ни одной точки создания рассылки: `/broadcast`, `/broadcasts`,
сессии черновика, инлайн-клавиатуры фильтров и рендер отчётов удаляются
(перечень — §10). Панель становится единственным способом завести,
запланировать, отменить и повторить рассылку.

Панель по-прежнему **не отправляет сообщения сама**: она кладёт строку в
`broadcasts` со `status="scheduled"`, а `BroadcastWorker` (тик 15 с, батч 100
получателей) забирает её через `GetRunnableBroadcasts` и рассылает. Воркер
живёт в процессе бота, потому что только у него есть Telegram-клиент, но это
**транспорт, а не управление**: он ничего не решает про аудиторию и текст, лишь
исполняет строку из БД. Дублировать отправку в `admin/` нельзя — панель и бот
работают в одном процессе, второй экземпляр воркера недопустим.

Не входит: редактирование текста уже отправленной рассылки, работа с
`recipients_state` напрямую, шаблоны сообщений, A/B-тесты, отложенные серии.

## 2. Данные

```sql
CREATE TABLE broadcasts (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  filters TEXT NOT NULL DEFAULT '{}',        -- JSON BroadcastFilter
  message_text TEXT NOT NULL,                -- MarkdownV2
  status TEXT NOT NULL DEFAULT 'scheduled'
    CHECK (status IN ('scheduled','running','completed','failed','canceled')),
  planned_at DATETIME, started_at DATETIME, finished_at DATETIME,
  recipients_total INTEGER NOT NULL DEFAULT 0,
  sent_count INTEGER NOT NULL DEFAULT 0,
  blocked_count INTEGER NOT NULL DEFAULT 0,
  unreachable_count INTEGER NOT NULL DEFAULT 0,
  failed_count INTEGER NOT NULL DEFAULT 0,
  last_error TEXT NOT NULL DEFAULT '',
  retry_at DATETIME, retry_count INTEGER NOT NULL DEFAULT 0,
  delivery_report TEXT NOT NULL DEFAULT '{}',
  recipients_state TEXT NOT NULL DEFAULT '{"snapshot":false,"recipients":[]}',
  idempotency_key TEXT,                      -- миграция 042, уникальный индекс; NULL = без ключа
  created_at DATETIME NOT NULL, updated_at DATETIME NOT NULL
);
```

`idempotency_key` (миграция `042_broadcast_idempotency_key`): nullable,
уникальный индекс `idx_broadcasts_idempotency_key`. NULL — рассылки без
ключа (internal/legacy создания); в SQLite уникальный индекс допускает
несколько NULL. Существующие строки backfill'ятся значениями `legacy:<id>`.
Down-миграция удаляет индекс и колонку.

`BroadcastFilter` (`internal/database/broadcasts.go`):

```json
{"plan_type":"paid|free","subscription_status":"active|revoked|all",
 "registered_after":"RFC3339","registered_before":"RFC3339",
 "inactive_days":7,"ever_paid":true}
```

Семантика (из `applyBroadcastFilter`), которую панель обязана показать честно:

- аудитория — **дедуплицированные** `telegram_id` из `subscriptions` с
  `telegram_id > 0`; пользователи без подписки в рассылку не попадают;
- `subscription_status` пустой = `active`; `revoked` и `all` — явные варианты;
- `expired` как статус фильтра отключает аудиторию полностью (`1 = 0`) —
  в UI такого варианта быть не должно;
- триальные планы исключаются всегда (`plan_id NOT IN (... trial ...)`);
- `plan_type=paid` — `product_id IS NOT NULL OR price_paid_cents > 0`;
- `inactive_days=0` — кто ни разу не обращался (`last_request IS NULL`).

Существующие методы: `CreateBroadcast`, `GetBroadcast`, `ListBroadcasts`,
`UpdateBroadcast` (**только** статус, счётчики, `finished_at`, `retry_at`,
`delivery_report`), `CancelBroadcast` (scheduled|running → canceled),
`GetRunnableBroadcasts`, `SnapshotBroadcastRecipients`,
`GetBroadcastRecipientsStats`, `broadcastAudienceQuery`/`applyBroadcastFilter`
(приватные, в том же пакете — новые методы их переиспользуют).

## 3. Права и guard'ы

| Операция | Условие отказа | Код |
|---|---|---|
| create | `name` пустой или > 255 | `400 validation` `details.name` |
| create | `message_text` пустой или > 4096 символов | `400 validation` `details.message_text` |
| create | неизвестное значение `plan_type`/`subscription_status` | `400 validation` `details.filters` |
| create | `planned_at` в прошлом более чем на 5 минут | `400 validation` `details.planned_at` |
| create | аудитория пуста | `409 in_use`, `details.audience=0` |
| create | нет заголовка `Idempotency-Key` (после trim пусто) | `400 validation`, `details.idempotency_key` |
| create | `Idempotency-Key` длиннее 128 символов | `400 validation`, `details.idempotency_key` |
| create | тот же ключ, другой payload | `409 conflict`, `details.existing_id` |
| create replay | тот же ключ, тот же payload | `201` + деталь существующей рассылки, **без** нового `broadcast_created` |
| update | статус ≠ `scheduled` (уже пишется или завершена) | `409 in_use`, `details.status` |
| cancel | статус не `scheduled`/`running` | `409 stale` |
| cancel | `CancelBroadcast` вернул `canceled=false` (состояние изменилось между pre-check и UPDATE) | `409 stale`, аудит `broadcast_canceled` **не** пишется |
| delete | статус `running` | `409 in_use` |
| retry | статус не `failed` (кроме уже перепланованной `scheduled` — повторный retry = `200`, no-op) | `409 stale` |
| deactivate-blocked | статус не `completed`/`failed` | `409 stale` |
| deactivate-blocked | нет заблокировавших или недоступных | `409 in_use`, `details.blocked=0` |

Создание разрешено только как черновик или запланированная рассылка; отправка
стартует сама, когда наступает `planned_at` (или сразу, если `planned_at`
пустой) и воркер делает очередной тик.

### Передача ответственности с бота (обязательно в том же PR)

> Статус: выполнено (2026-11-06). Перечисленные ниже файлы в
> `internal/bot/` отсутствуют; от бот-части остались воркер доставки,
> константы и классификация ошибок — текущее устройство описано в
> `doc/broadcast.md`.

Экран и удаление ботовских сценариев делаются **одним коммитом**: промежуточное
состояние, где рассылки нельзя завести вообще, недопустимо.

Удаляется из `internal/bot/`:

| Файл | Что это |
|---|---|
| `broadcast_flow.go` (719) | `/broadcast`: черновик → предпросмотр → подтверждение |
| `broadcast_filters.go` (184) | инлайн-клавиатуры фильтров и расписания |
| `broadcast_callbacks.go` (21) | обработка callback'ов рассылки |
| `broadcast_report.go` (237) | `/broadcasts` и рендер отчёта в чат |
| `admin_broadcast_test.go` (767) | тесты удалённого флоу |
| `broadcast_admin_flow_test.go` (580) | тесты удалённого флоу |

Правится в `internal/bot/handler.go`: убрать команды `broadcast` и `broadcasts`
из списка, поля `broadcastSessions`/`broadcastMu`, ветки в `HandleCommand`,
перехват «сообщение = текст черновика», `broadcastSessionActive` и связанные
хелперы. Пункт меню для админа убирается там же, где строится клавиатура
админ-меню.

Правится `internal/bot/callback.go`: удаляются ветки `broadcast_cancel`,
`broadcast_cancel_<id>`, `broadcast_retry_<id>`, `broadcast_details_<id>`,
`broadcast_deactivate_prompt_<id>`, `broadcast_deactivate_exec_<id>`.
**Ни одна функция при этом не теряется:**

| Что умел бот | Куда переходит |
|---|---|
| отмена | `POST /admin/api/broadcasts/{id}/cancel` → `CancelBroadcast` |
| повтор `failed` | `POST /admin/api/broadcasts/{id}/retry` → `ResetBroadcastRetry` |
| отчёт | детальная страница `#/broadcasts/{id}` (§7) |
| деактивация заблокировавших | `POST /admin/api/broadcasts/{id}/deactivate-blocked` → `SubscriptionService.DeactivateBlockedBroadcastRecipients` |

Последняя — не косметика: бот выключал подписки тех, кто заблокировал его
(`status=revoked` + снятие VPN-доступа) по итогам рассылки. В панели это
кнопка на детальной странице с подтверждением и точными числами
(`blocked_count`, `unreachable_count`) из ответа сервиса
`{targets, revoked, failed}`; частичный сбой показывается как предупреждение,
а не как успех.

**Остаётся:** `broadcast_worker.go` (транспорт), `broadcast_constants.go`,
`broadcast_errors.go` — их используют воркер и `receivedBroadcast`-путь.

Правится в `tests/e2e/admin_test.go`: сценарии `/broadcast`
(`runBroadcastFlow` и три кейса вокруг него) удаляются — они тестируют
удалённый флоу; проверка «не-админ не может `/broadcast`» тоже удаляется
вместе с командой. Тест восстановления рассылки после рестарта
(`broadcastRecipientLease`) остаётся: он проверяет воркер, а не чат-флоу.

Новые e2e-сценарии для панели не пишутся: панель проверяется через
`admin/broadcasts_test.go` и ручной чек-лист.

## 4. API

| Method | Path | Query/Body | Ответ |
|---|---|---|---|
| GET | `/admin/api/broadcasts` | `?limit=&offset=&status=` | `{"items":[…],"total":N}` |
| GET | `/admin/api/broadcasts/{id}` | — | деталь |
| POST | `/admin/api/broadcasts` | broadcast + header `Idempotency-Key` | `201` + деталь; replay — та же деталь без второго аудита, конфликт payload — `409 conflict` |
| PUT | `/admin/api/broadcasts/{id}` | broadcast | `200` + деталь |
| POST | `/admin/api/broadcasts/{id}/cancel` | — | `200` + деталь |
| POST | `/admin/api/broadcasts/{id}/retry` | — | `200` + деталь; `failed`- и залипшие `sending`-получатели сбрасываются в `pending` (сообщение и аудитория сохраняются), повтор идемпотентен |
| POST | `/admin/api/broadcasts/{id}/deactivate-blocked` | — | `200` + `{"targets":N,"revoked":N,"failed":N}`; длительная синхронная операция — `WriteTimeout` сервера панели поднят до 5 мин (25 нод × 10 c), чтобы не было «сделано на сервере, 500 оператору» |
| DELETE | `/admin/api/broadcasts/{id}` | — | `200` + `{"id":N,"deleted":true}` |
| GET | `/admin/api/broadcasts/audience` | `?plan_type=&subscription_status=&inactive_days=&ever_paid=&registered_after=&registered_before=` | `{"count":N}` |
| POST | `/admin/api/broadcasts/preview` | broadcast | `200` + предпросмотр (ничего не создаёт) |

Ответ `POST /admin/api/broadcasts/preview`:

```json
{"audience_count":3120,"filters_text":"Платные · Все статусы","planned_at":null,
 "message_runs":[{"type":"text","text":"Скидка","url":"","bold":true,"italic":false,"strike":false,"code":false}]}
```

`message_runs` — готовые фрагменты сообщения: `type` (`text`/`pre`), `text`,
`url` (непустой — кликабельная ссылка), флаги `bold`/`italic`/`strike`/`code`.
Панель рисует их как есть, без своего разбора Markdown.

Предпросмотр применяет те же guard'ы, что и создание (длина названия и текста,
белый список фильтров, `planned_at` не в прошлом), но **не** отказывает при
пустой аудитории: ноль показывается числом, отправку блокирует интерфейс.

`limit` по умолчанию 50, максимум 200, сортировка `id desc` (история растёт —
это единственная «растущая» таблица, добавленная сверх списка ADR §3).

DTO списка:

```json
{
  "id": 12,
  "name": "Чёрная пятница",
  "status": "running",
  "planned_at": "2026-11-05T09:00:00Z",
  "started_at": "2026-11-05T09:00:14Z",
  "finished_at": null,
  "recipients_total": 3120,
  "sent_count": 1400,
  "blocked_count": 12,
  "unreachable_count": 3,
  "failed_count": 1,
  "last_error": "",
  "retry_at": null,
  "created_at": "2026-11-04T18:00:00Z"
}
```

Деталь добавляет `filters` (распарсенный объект), `message_text`,
`filters_text` (человекочитаемое `BroadcastFilter.String()`), `retry_count`,
`snapshot_taken` (из `recipients_state.snapshot`), `errors_preview` — первые
20 записей `delivery_report.errors` вида `{"telegram_id":N,"error":"…"}`.

Полный `delivery_report` не отдаётся: массивы доставляемых/заблокированных
могут весить мегабайты, а в UI нужны только счётчики и ошибки.

Тело запроса создания/правки:

```json
{"name":"Чёрная пятница","message_text":"…","filters":{"plan_type":"paid","subscription_status":"active"},"planned_at":"2026-11-05T09:00:00Z"}
```

`planned_at: null` = «отправить при ближайшем тике».

### Идемпотентность создания (миграция 042)

`POST /admin/api/broadcasts` требует заголовок `Idempotency-Key`: после trim
1..128 символов, иначе `400 validation` с `details.idempotency_key`.

- **Replay**: тот же ключ + тот же payload (`name`, `message_text`,
  `filters`, `planned_at`) → `201` с деталью существующей рассылки (тот же
  `id`); новая строка не создаётся, `broadcast_created` в аудит пишется
  один раз — на первое создание. Replay **не зависит от текущей
  аудитории**: если после первого создания все подписки отозваны или
  удалены, повтор того же ключа и payload всё равно возвращает `201`, а не
  `409 in_use` — классификация ключа выполняется до guard'а пустой
  аудитории (`ResolveBroadcastCreate` в `BroadcastStore`).
- **Conflict**: тот же ключ с другим payload → `409 conflict`,
  `details.existing_id` — id существующей рассылки.
- Гонка между pre-check и вставкой закрывается в `CreateBroadcast`:
  после любой ошибки вставки существующая строка перечитывается и
  классифицируется заново — клиент получает replay или conflict, но не 500;
  строку с ключом уже удалили — возвращается исходная ошибка вставки.

Сравниваются только поля payload; статусы/счётчики, которые меняет воркер,
на идемпотентность не влияют.

UI (`Broadcasts.svelte`): ключ генерируется через `crypto.getRandomValues`
при открытии формы, сохраняется между попытками отправки одного payload
(retry после сетевой ошибки возвращает уже созданную рассылку, а не дубль)
и пересоздаётся при изменении любого поля payload; повторный клик по
«Отправить» при `saving=true` отбрасывается.

## 5. Сервер

Файл `internal/database/broadcasts_admin.go`:

```go
type BroadcastOverview struct {
    Broadcast
    SnapshotTaken bool
    ErrorCount    int64
}

func (s *Service) ListBroadcastOverviews(ctx context.Context, status string, limit, offset int) ([]BroadcastOverview, int64, error)
func (s *Service) CountBroadcastAudience(ctx context.Context, f BroadcastFilter) (int64, error)
func (s *Service) UpdateBroadcastDraft(ctx context.Context, b *Broadcast) error
func (s *Service) DeleteBroadcast(ctx context.Context, id uint) error
func (s *Service) ResetBroadcastRetry(ctx context.Context, id uint, now time.Time) (bool, error)
```

Поведение:

- `CountBroadcastAudience` = `broadcastAudienceQuery(ctx, f).Distinct("telegram_id").Count()`;
  никакой отдельной SQL-копии фильтра;
- `UpdateBroadcastDraft` пишет `name`, `filters`, `message_text`, `planned_at`,
  `updated_at` **только** при `status = 'scheduled'`; иначе `ErrBroadcastLocked`.
  `UpdateBroadcast` для этого не годится — он селектит другой набор колонок;
- `DeleteBroadcast` удаляет строку при статусе ≠ `running`, иначе `ErrBroadcastLocked`;
  отсутствующая строка → `ErrBroadcastNotFound`;
- `ResetBroadcastRetry` допускает только `failed` → `status='scheduled'`,
  `retry_at=NULL`, `last_error` сохраняется; иначе `ErrBroadcastLocked`;
  `retry_at` в ответе не возвращается — деталь перечитывается хендлером
  (`writeBroadcastAfter`). Уже перепланованная (`status='scheduled'`)
  рассылка — no-op: `applied=false` без ошибки, хендлер отвечает `200` и **не**
  пишет `broadcast_retried`; флаг `applied` в этом и смысл — отличить реальное
  переоткрытие от повторного клика.

Sentinel-ошибки: `ErrBroadcastInvalid`, `ErrBroadcastLocked`,
`ErrBroadcastAudienceEmpty`, `ErrBroadcastNotFound` (существует),
`ErrBroadcastIdempotencyConflict` и `ErrBroadcastIdempotencyReplay`
(миграция 042); две последние разворачиваются из типизированных
`*BroadcastIdempotencyConflictError` / `*BroadcastIdempotencyReplayError`,
несущих `Existing Broadcast` — id существующей строки для ответа 409/201.

`CreateBroadcast` идемпотентен при заданном `IdempotencyKey`:
pre-check по ключу, вставка, при ошибке вставки — повторный lookup и
классификация (replay/conflict) по payload. Сигнатура метода не
меняется (24 вызова в репозитории). Хендлер вызывает
`ResolveBroadcastCreate` до guard'а пустой аудитории, чтобы replay/conflict
не зависели от её текущего состава.

Хендлеры `admin/broadcasts.go` вызывают только эти методы. Отправки нет.

Разбор текста для превью — `utils.ParseMarkdownV2` (`internal/utils/markdown.go`):
он применяет тот же `EscapeMarkdownV2`, что и воркер рассылки, и разбирает
результат как MarkdownV2. Отдельного «разметчика» в панели нет — превью и
доставка читают один и тот же текст.

## 6. Аудит

| Операция | Событие |
|---|---|
| создание | `broadcast_created` (`entity_type=broadcast`, `entity_id=id`) |
| правка черновика | `broadcast_updated` (old/new: `name`, `filters`, `planned_at`; `message_text` — **хэш и длина**, не текст) |
| отмена | `broadcast_canceled` |
| повтор | `broadcast_retried` (`details.retry_count`) |
| удаление | `broadcast_deleted` |

`message_text` не пишется в аудит целиком: это пользовательский контент, он уже
лежит в таблице. Хранится `{"len":1234,"sha256":"…"}`.

Конструкторы — в `internal/database/audit_log.go`, `actor_type=admin`,
`actor_id=0`.

## 7. UI

`admin/src/views/Broadcasts.svelte` (список), `admin/src/views/BroadcastDetail.svelte`
(`#/broadcasts/{id}`, id приходит пропом — роутер общий, см. `00-common.md`),
форма — в `Broadcasts.svelte` как модалка (≤ 12 полей). Запросы — через
`api.get/post/put/del`.

Список: `ID · НАЗВАНИЕ · СТАТУС · ПРОГРЕСС · ПЛАН · НАЧАЛО · ОШИБКИ · ДЕЙСТВИЯ`.

- прогресс — полоска `sent/total` + текст `1400 / 3120`; для `scheduled` — «ждёт 09:00»;
- `failed` — красный бейдж + `last_error` в тултипе;
- ошибки — `failed_count`; 0 серым;
- действия: «Открыть», «Отменить» (только scheduled/running), «Повторить» (только failed), «Удалить» (не running).

Форма (создание/правка черновика) — **шаг 1**:

1. название;
2. фильтры: `plan_type` (все / платные / бесплатные), `subscription_status`
   (активные / отозванные / все), «не заходили, дней» (число, 0 = ни разу),
   «платили хотя бы раз» (чекбокс с трёхсостоянием: не важно / да / нет),
   даты регистрации `после`/`до`;
3. предпросмотр аудитории: `«Получателей: 3120»`, обновляется с debounce 400 мс,
   при 0 — предупреждение (кнопка превью остаётся активной: ноль виден в превью);
4. текст сообщения: `textarea`, счётчик `1234 / 4096`, подсказка «длинный текст
   уйдёт несколькими сообщениями» (бот режет по 4096) и список поддерживаемой
   разметки Telegram;
5. расписание: «сразу после подтверждения» или дата-время (локаль, отправляется UTC).

Кнопка формы — **«Просмотр»**, а не «Сохранить»: она ничего не создаёт и не
отправляет, а открывает шаг 2.

**Шаг 2 — предпросмотр** (модальное окно, отдельный экран состояния):

- «Получателей: 3120» — точное число на момент превью;
- «Аудитория» — фильтр словами (`BroadcastFilter.String()`);
- «Отправка» — «сразу после подтверждения» или дата-время;
- сообщение в виде пузыря: текст, разобранный так же, как его отрисует
  Telegram (жирный, курсив, зачёркнутый, код, блок кода, ссылки);
- действия: «Назад к форме» (вернуть форму с фокусом в тексте сообщения) и
  подтверждение — «Отправить 3120 получателям»
  (при `planned_at` — «Запланировать 3120 получателям»).

Подтверждение с точным числом получателей обязательно: без него запрос
`POST`/`PUT` не уходит. При пустой аудитории подтверждение заблокировано.

Текст разбирает сервер (`utils.ParseMarkdownV2`): тот же `EscapeMarkdownV2`,
который применяет воркер рассылки, поэтому превью не может разойтись с
доставкой. Поддерживаются только конструкции, которые воркер оставляет
MarkdownV2: `*жирный*`, `_курсив_`, `~зачёркнутый~`, `` `код` ``,
```` ```блок кода``` ````, `[текст](ссылка)`. Заголовки (`#`), подчёркивание
(`__`) и спойлеры (`||`) Telegram в MarkdownV2 не поддерживает — воркер
экранирует их, и в превью они видны обычным текстом.

Деталь: карточка «Прогресс» (полоска, счётчики доставлено/заблокировано/
недоступно/ошибок), карточка «Аудитория» (`filters_text` + число),
карточка «Текст» (monospace, без рендера MarkdownV2), таблица первых 20 ошибок
(`telegram_id`, причина), панель действий.

Состояния: загрузка, пусто («Рассылок ещё не было»), ошибка, «только чтение».
Баннер «только чтение» показывается тогда и только тогда, когда недоступна
**ни одна** мутация (`!canCancel() && !canRetry() && !canDeactivate()`):
`completed` с заблокировавшими получателями остаётся деактивируемым, и
баннер не должен противоречить кнопке рядом.

## 8. Тесты

`internal/database/broadcasts_admin_test.go`:

| Кейс | Ожидание |
|---|---|
| count аудитории с пустым фильтром | равен числу активных неоплаченных бесплатных подписок, триал исключён |
| count с `plan_type=paid` | только с `product_id`/`price_paid_cents` |
| count с `subscription_status=expired` | 0 (фильтр отключает аудиторию) |
| count дедуплицирует | два активных подписки одного telegram_id дают 1 |
| update draft scheduled | поля изменились, `message_text` новый |
| update running | `ErrBroadcastLocked` |
| delete running | `ErrBroadcastLocked` |
| delete completed | строка удалена |
| reset retry на failed | `status=scheduled`, `retry_at=NULL` |
| reset retry на completed | `ErrBroadcastLocked` |
| пагинация | items не пересекаются, `total` стабилен |

`admin/broadcasts_test.go` — HTTP: `201` создание с аудиторией,
деактивация заблокировавших на `completed` возвращает счётчики и вызывает
сервис, на `running` — `409 stale`, `400` на пустой
текст и на `filters={"plan_type":"vip"}`, `409` при пустой аудитории, `409`
на правку running, `200` отмена, `401` без токена, отсутствие
`delivery_report` в ответе списка.

Идемпотентность создания (`TestAPI_BroadcastsCreate_IdempotencyKey`):
без ключа — `400 validation` с упоминанием idempotency; ключ длиннее 128
символов — `400`; тот же ключ + тот же payload дважды — оба ответа `201` с
одним `id`, в таблице одна строка, `broadcast_created` в аудите один;
тот же ключ с другим payload — `201`/`409 conflict`, строка одна;
regression: после первого создания аудитория опустела (подписка отозвана) —
retry того же ключа и payload возвращает `201` с тем же `id`, одна строка,
один audit, конфликт с другим payload по-прежнему `409`.

Предпросмотр: `200` с точным числом получателей и разобранным текстом,
таблица `broadcasts` после превью пуста, пустая аудитория — `200` с нулём,
невалидный черновик — `400`, неизвестный фильтр — `400`, без токена — `401`.

`internal/utils/markdown_test.go` — разбор `ParseMarkdownV2`: жирный, курсив,
зачёркнутый, код, блок кода, ссылка, небезопасная схема ссылки, незакрытая
конструкция (остаётся текстом), заголовки (не поддерживаются Telegram),
вложенность стилей, а также `EscapeMarkdownV2` для вложенной конструкции
(разделители вложенной не экранируются).

## 9. Критерии приёмки

- [x] Ни один маршрут панели не отправляет сообщения в Telegram (проверяется отсутствием `tgbotapi` в `admin/`). — проверено: в admin/ нет tgbotapi (греп 0); создание пишет только строку — admin/broadcasts.go:224,284.
- [x] Созданная рассылка реально уходит: после сохранения черновика воркер берёт её в течение ~15 с (проверка вручную на тестовом боте). — проверено: e2e TestE2E_BroadcastDraftDeliveredAfterCreate (tests/e2e/admin_test.go) — черновик scheduled уходит получателю через прод-воркер StartBroadcastWorker ровно один раз, recipients_total=1, событие broadcast_started несёт реальный размер аудитории; интервал тика 15 с — internal/bot/broadcast_constants.go:32. Реальная сетевая доставка в Telegram в e2e подменена фейком и остаётся ручной проверкой на тестовом боте.
- [x] Число получателей в диалоге совпадает с `recipients_total` после старта. — проверено: SnapshotBroadcastRecipients публикует recipients_total в той же транзакции (internal/database/broadcast_recipients.go), TestSnapshotBroadcastRecipients_PublishesTotalWhileRunning; диалог и снапшот делят предикат — internal/database/broadcast_recipients.go:478.
- [x] Правка и удаление заблокированы для `running` и для завершённых (кроме удаления завершённых). — проверено: admin/broadcasts.go:344,474,556; ErrBroadcastLocked — internal/database/broadcasts_admin.go:23; TestAPI_BroadcastsUpdate_Running, TestAPI_BroadcastsDelete.
- [x] `message_text` не попадает в аудит (только длина и хэш). — проверено: audit_log.go:866-873 (только len + sha256), снапшот полей :877-892, diff изменённых полей :283-304.
- [x] Ошибки доставки видны в детали (первые 20) и их число — в списке. — проверено: broadcastErrorsPreview=20 (admin/broadcasts.go:47, срез :618-636), failed_count в списке (:77); TestAPI_BroadcastsDetail_ErrorsPreview, TestAPI_BroadcastsList_NoDeliveryReport.
- [x] Отмена переводит `running` в `canceled`, и воркер прекращает отправку на следующем батче. — проверено: CancelBroadcast — internal/database/broadcast_recipients.go:331; панель admin/broadcasts.go:395; воркер проверяет статус перед батчем (internal/bot/broadcast_worker.go:155-157), контекст кампании — :112-113; TestBroadcastRecipientClaimStopsAfterCancel, TestAPI_BroadcastsCancel.
- [x] В боте нет команд `/broadcast` и `/broadcasts`, нет сессий черновика и инлайн-клавиатур рассылки. — проверено: греп /broadcast|bfilter_|broadcast_cancel|broadcast_details|broadcast_retry по internal/bot = 0; нет сессий черновика (internal/bot/handler.go:816); command.go без broadcast.
- [x] `go test ./internal/bot/ ./tests/e2e/` зелёный после удаления флоу (остались только тесты воркера). — проверено: прогнано 2026-11-05: go test ./internal/bot/ ./tests/e2e/ -count=1 — ok (2.8s / 7.6s), плюс -race ./internal/bot/ — ok; тесты флоу команд удалены, остались тесты воркера.
- [x] В процессе ровно один `BroadcastWorker` (панель не запускает второй). — проверено: единственный старт — cmd/bot/main.go:686 (StartBroadcastWorker), создание один раз — internal/bot/handler.go:139; в admin/ нет StartBroadcastWorker/NewBroadcastWorker.
- [x] Деактивация заблокировавших доступна из панели и повторяет поведение бота (revoked + deprovision), включая частичный сбой. — проверено: seam BroadcastDeactivator (admin/broadcasts.go:36-40, admin/server.go:133-138); сервис revoked+deprovision+частичный сбой — internal/service/subscription_deactivate.go; TestDeactivateBlockedBroadcastRecipients_RevokesAndDeprovisions/_ReportsPartialFailure/_RetriesFailedDeprovision, HTTP TestAPI_BroadcastsDeactivate_Completed/_PartialFailure/_Guards.
- [x] Перед отправкой показывается предпросмотр: точное число получателей, выбранные фильтры, расписание и текст так, как его увидит получатель. Кнопка формы «Просмотр» ничего не создаёт. — проверено: `POST /admin/api/broadcasts/preview` (admin/broadcasts.go) — dry-run без записи в `broadcasts`; разбор текста — `utils.ParseMarkdownV2` (тот же `EscapeMarkdownV2`, что у воркера); UI: `Broadcasts.svelte` — форма → превью → «Назад к форме» / «Отправить N получателям»; тесты TestAPI_BroadcastsPreview/_Guards, TestParseMarkdownV2; живая проверка в браузере: превью показывает 64 получателя, жирный/курсив/зачёркнутый/ссылку и `# Заголовок` обычным текстом, подтверждение создаёт ровно одну рассылку.
- [x] Создание идемпотентно: `Idempotency-Key` обязателен (после trim 1..128 символов), replay того же payload возвращает ту же рассылку с `201` и одним `broadcast_created` в аудите, тот же ключ с другим payload — `409 conflict`; replay/conflict не зависят от текущей аудитории (классификация до guard'а пустой аудитории). — проверено: миграция 042 (nullable `idempotency_key`, backfill `legacy:<id>`, unique index); `CreateBroadcast` — pre-check + повторный lookup после ошибки вставки, sentinel'ы + `*BroadcastIdempotencyReplayError`/`*BroadcastIdempotencyConflictError` с `Existing` (internal/database/broadcasts.go); хендлер — `idempotencyKeyFromHeader` (400 validation), `ResolveBroadcastCreate` до `CountBroadcastAudience`, replay → `201` без второго аудита, conflict → `409 conflict` (admin/broadcasts.go); UI — `crypto.getRandomValues`, ключ сохраняется для retry и пересоздаётся при изменении payload, guard `saving` (Broadcasts.svelte); тесты — TestAPI_BroadcastsCreate_IdempotencyKey (missing/oversized/replay/conflict/audience-drift).

## 10. Файлы

Создаёт:

- `internal/database/broadcasts_admin.go` + `_test.go`
- `admin/broadcasts.go` + `_test.go`
- `admin/src/views/Broadcasts.svelte`, `admin/src/views/BroadcastDetail.svelte`

Изменяет: `internal/database/audit_log.go` (константы и конструкторы
`broadcast_*`).

Правит одной строкой: `routes` и меню в `App.svelte`, маршруты в `Handler()`.

Изменяет `internal/bot/` в объёме §3.1 (удаление авторского флоу) и
`tests/e2e/admin_test.go` (удаление `runBroadcastFlow` и его кейсов).

Не трогает: `broadcast_worker.go`, `broadcast_constants.go`,
`broadcast_errors.go`, `admin/src/lib/*`, `admin/dist/*`.

## 11. Вне скоупа

- отправка сообщений из панели (только очередь БД);
- редактирование текста после старта рассылки;
- шаблоны и персонализация (`{name}` и т.п.);
- работа со списком получателей (просмотр `recipients_state`, повтор отдельным
  адресатам);
- планировщик серий и отложенных цепочек;
- предпросмотр MarkdownV2-рендеринга (риск расхождения с Telegram — не делаем).
