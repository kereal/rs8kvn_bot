# 11 — Триалы (только чтение)

Эталон структуры: [01-products.md](01-products.md). Общие правила:
[00-common.md](00-common.md), контракт: [ADR-0002](../../adr/0002-admin-panel-contract.md).

## 1. Цель и границы

Экран антифрода триал-запросов: сколько раз просили бесплатный триал, с каких
IP, когда. Запись ведёт бот (`trial_requests`), панель только читает.

**Строго read-only**: ни одной мутации, ни одного аудита (чтение не аудируется).

Не входит: одобрение/отказ триала из панели, блокировка IP, удаление записей,
настройка лимитов антифрода, экспорт. Всё это — изменение состояния домена и
вне контракта ADR-0002 §2 (панель меняет конфигурацию, а не состояния).

## 2. Данные

`trial_requests` (пишет бот, читает панель):

| Поле | Тип | Смысл |
|---|---|---|
| `id` | INTEGER PK | порядок запросов |
| `ip` | TEXT NOT NULL | IP клиента, запросившего триал |
| `created_at` | DATETIME NOT NULL | время запроса (UTC) |

Статистика считается по `created_at >= now-24h` в UTC; отдельной таблицы
агрегатов нет — выборка по индексу `created_at`.

## 3. Права и guard'ы

| Операция | Условие отказа | Код |
|---|---|---|
| list | `limit`/`offset` не числа или отрицательный `offset` | `400 bad_request` |
| list | `limit` > 200 | clamp до 200, не ошибка |
| list | любой `sort`/`order` (сортировка фиксирована: `id DESC`) | `400 bad_request` |
| stats | — | всегда `200` |

## 4. API

| Method | Path | Query | Ответ |
|---|---|---|---|
| GET | `/admin/api/trials` | `?limit=&offset=` | `{"items":[…],"total":N}` |
| GET | `/admin/api/trials/stats` | — | `{"requests_24h":N,"unique_ips_24h":N,"top_ips":[{"ip":str,"count":N}]}` |

DTO списка (поле-в-поле):

```json
{"items":[{"id":42,"ip":"203.0.113.7","created_at":"2026-11-28T09:12:00Z"}],"total":312}
```

DTO статистики: `top_ips` — до 10 IP по убыванию числа запросов за 24 ч;
пустой массив при отсутствии данных (`[]`, не `null`).

## 5. Сервер

`internal/database/trials.go` (чтение; запись — бот):

```go
func (s *Service) ListTrialRequests(ctx context.Context, limit, offset int) ([]TrialRequest, int64, error)
func (s *Service) GetTrialRequestStats(ctx context.Context) (TrialRequestStats, error)
```

Оба — один SQL + COUNT по тем же условиям (N+1 запрещён). Хендлеры —
`admin/trials.go`, узкий `TrialStore`; `Sort`-whitelist пуст намеренно, поэтому
`parseListParams(..., nil)` отвергает `sort`/`order`.

## 6. Аудит

**Не пишется** — мутаций нет.

## 7. UI

`admin/src/views/TrialRequests.svelte`, маршрут `#/trials`.

- карточки KPI: «Запросов за 24 ч», «Уникальных IP»;
- таблица «Топ IP за сутки»: `IP · Запросов`;
- таблица запросов: `ID · IP · ВРЕМЯ` (`formatDate`), пагинация как у остальных
  списков (50 по умолчанию, 200 максимум);
- состояния: загрузка, пусто («Триал-запросов ещё нет»), ошибка (текст из
  `humanError` + «Повторить»);
- клиентских фильтров нет: сортировка фиксирована, поиск по IP не специфицирован.

## 8. Тесты

`admin/trials_test.go`:

| Тест | Проверяет |
|---|---|
| `TestAPI_TrialsList` | `200`, только `id/ip/created_at`, `total` |
| `TestAPI_TrialsListPagination` | `items` и `total` согласованы, без дублей |
| `TestAPI_TrialsListRejectsBadParams` | `400 bad_request` на битые `limit/offset` и `sort` (сортировка фиксирована) |
| `TestAPI_TrialsStats` | `requests_24h`, `unique_ips_24h`, топ по убыванию |
| `TestAPI_TrialsStatsEmpty` | нули и `top_ips: []`, не `null` |
| `TestAPI_TrialsRequiresToken` | `401` на обоих маршрутах |

## 9. Критерии приёмки

- [x] Список отдаёт только `id/ip/created_at`, без полей других таблиц.
- [x] Статистика считается за 24 ч UTC и не смешивает окна.
- [x] Мутаций нет: в пакете `admin` нет SQL к `trial_requests`, только чтение
      через методы БД.
- [x] `401` и `Cache-Control: no-store` — общие для всех `/admin/api/*`.

## 10. Файлы

Создаёт/владеет: `admin/trials.go`, `admin/trials_test.go`,
`admin/src/views/TrialRequests.svelte`.
Правит одной строкой: `routes` в `App.svelte`, `mux.HandleFunc` в `Handler()`
(уже заведены), строку в `adminAPIRoutes` (`admin/contract_test.go`).

## 11. Вне скоупа

- одобрение/отказ/выдача триала из панели;
- блокировка IP и правка лимитов антифрода;
- удаление записей и экспорт.
