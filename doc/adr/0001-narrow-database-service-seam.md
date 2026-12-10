# ADR-0001: Сужение шва `DatabaseService` до пер-срезовых интерфейсов

- **Статус:** Accepted
- **Дата:** 2026-07-09
- **Происхождение:** архитектурный обзор (Кандидат 1), петля grilling

## Контекст

`interfaces.DatabaseService` — «божественный» интерфейс, композиция 8 под-интерфейсов
(`SubscriptionRepository`, `SubscriptionNodeRepository`, `TrialRepository`, `NodeRepository`,
`InviteRepository`, `PlanRepository`, `ProductRepository`, `OrderRepository`) плюс корневые
методы (`Ping`, `Close`, `GetPoolStats`, `Transaction`, админ-методы планов). Суммарно ~60 методов.
Узкие под-интерфейсы были определены, но ни один потребитель их не использовал — каждый брал
весь `DatabaseService`. Следствие: гигантский hand-rolled фейк в `internal/testutil/testutil.go`
(1114 строк, по `XxxFunc`-полю на метод), который почти каждый тест инстанцирует целиком ради
стаба 1–2 методов.

Цель: сделать шов на стороне вызова узким (мелкий интерфейс, глубокая реализация), чтобы каждый
модуль явно объявлял только тот срез БД, который вызывает, и тесты стабили только нужное.

## Решение

1. Потребители переведены с `interfaces.DatabaseService` на узкие срезы:
   - `internal/subserver` → `interfaces.SubscriptionRepository`
   - `internal/web` → составной `interfaces.WebRepository` =
     `SubscriptionRepository` + `InviteRepository` + `TrialRepository` + `PlanRepository`
     (web отдаёт `s.db` в `subserver.HandleSubscription`, поэтому `SubscriptionRepository`
     обязателен; Node/Order/SubscriptionNode/Product выброшены)
   - `internal/scheduler/subscription_expire_worker.go` → `interfaces.SubscriptionRepository`
   - Широкие модули (`SubscriptionService`, bot-`Handler`, `SyncService`, `OrderService`) оставлены
     на составном `DatabaseService` (им реально нужно большинство срезов).
2. Изначально `interfaces.DatabaseService` оставался как composition root в `cmd/bot/main.go`;
   в бизнес-модулях как тип параметра он больше не используется. По состоянию на 2026-12-10
   composition root (`cmd/bot/main.go`) держит конкретный `*database.Service` и сам вызывает
   на нём `Ping`/`Close`, а `interfaces.DatabaseService` как тип параметра не используется
   нигде: он остаётся составным контрактом с compile-time-проверкой
   (`internal/interfaces/interfaces.go`: `var _ DatabaseService = (*database.Service)(nil)`).
   Структурная типизация Go гарантирует, что `*database.Service` удовлетворяет любому узкому
   срезу — изменение compile-checked, тесты остаются зелёными.
3. В `internal/testutil/db_slice_fakes.go` добавлены пер-срезовые фейки (`*...Fake`, по одному на
   под-интерфейс) + конструкторы `NewSubscriptionRepository()`, `NewTrialRepository()` и т.д.
   для узких тестов. Плоский `DatabaseService` в `testutil.go` оставлен нетронутым.
   (Файл `db_slice_fakes.go` в репозитории больше не существует — судьба фейков описана
   в Дополнениях 2026-08-11 и 2026-10-31 ниже.)

## Отвергнутая альтернатива: сборка `DatabaseService` через embedding пер-срезовых фейков

Рассмотрено (вариант 3A в grilling): сделать `DatabaseService` структурой, embedding-ящей
пер-срезовые фейки, чтобы он «собирался из срезов». **Отклонено**, потому что Go не позволяет
задавать promoted-поле внутри composite literal: существующие тесты строят фейк как
`&testutil.DatabaseService{ GetPlanByNameFunc: ... }` (~40 мест, в основном `subscription_test.go`).
Embedding сломал бы их компиляцию — нарушил бы обратную совместимость, ради которой выбран 3A,
а не 3B (полная перепись фейка). Поэтому композиция реализована параллельными opt-in фейками,
а не через embedding.

## Последствия

- **Локальность:** зависимость модуля от БД стала самоописательной (читаешь тип параметра — видишь
  точный срез).
- **Leverage:** новые узкие тесты берут `testutil.NewXRepository()` и стабят только нужный срез;
  гигантский фейк можно не инстанцировать.
- Плоский `DatabaseService` сохранён — это дублирует часть поверхности фейка, но цена приемлема
   ради нулевого риска для 1776 существующих тестов. Миграция старых composite-literal тестов на
  пер-срезовые фейки — отдельная, опциональная работа.
- `DatabaseService` **не раздуваем обратно** в единый параметр у уже суженных модулей.

## Не переоткрывать

Будущие архитектурные обзоры НЕ должны предлагать «вернуть `DatabaseService` как единый тип
параметра у subserver/web/scheduler» или «собрать фейк через embedding» — обе темы разобраны здесь.

## Дополнение (2026-08-11)

Пер-срезовые фейки из `internal/testutil/db_slice_fakes.go` (пункт 3 решения) **удалены** коммитом
`5a06117` как мёртвый код: ни один тест не использовал ни один `*...Fake` тип (0 ссылок), а узкие
срезы покрываются структурной типизацией `*testutil.DatabaseService`. Плоский фейк остаётся
единственным. Это не меняет решение ADR — только убирает неиспользуемый дублирующий слой.

## Дополнение (2026-10-31): доработка — сужение широких модулей и расщепление фейка

Оставшиеся широкие потребители переведены на consumer-defined срезы (в `internal/interfaces`,
по образцу `WebRepository`): `SubscriptionStore` (SubscriptionService), `SyncStore` (SyncService
и `dbServicePlanStore`), `OrderStore` (OrderService), `BotStore` (bot.Handler; включает
invite/referral-методы, которые handler прокидывает в `ReferralHandler`/`ReferralCache`),
`ReferralCountSource`, `ReferralInviteStore`, `AuditLogWriter` (SubscriptionSyncWorker).
Из `interfaces.DatabaseService` удалены `Transaction` и `GetPoolStats` (0 production-вызовов);
`Ping`/`Close` выведены из интерфейса — composition root держит concrete `*database.Service`
и вызывает их на нём, отдельный `DatabaseLifecycle`-интерфейс не нужен. Мёртвые члены фейка
(plan-admin, `SeedDefaultData`, `GetSubscription`, lifecycle) удалены вместе с плоским фейком.

Составной `interfaces.DatabaseService` при этом не удалён: он по-прежнему объединяет
под-интерфейсы репозиториев (`SubscriptionNodeRepository`, `SubscriptionRepository`,
`TrialRepository`, `InviteRepository`, `NodeRepository`, `PlanRepository`,
`ProductRepository`, `OrderRepository`, `BroadcastRepository`, `AuditLogWriter`) и
проверяется compile-time ассертом `var _ DatabaseService = (*database.Service)(nil)`
(`internal/interfaces/interfaces.go`), но как тип параметра не используется ни в одном
модуле — composition root работает с конкретным `*database.Service`.

Плоский фейк `testutil.DatabaseService` (2185 строк, зеркалил доменную логику: bitmask-claim,
broadcast state-машину, CAS с расчётом expiry) заменён per-consumer фейками — plain-структуры
с map/slice-полями и Func-override'ами, без зеркалирования доменной логики (дефолты — простая
storage-семантика или явная ошибка «Func is not set»; доменную семантику тестирует real SQLite
через `testutil.NewTestDatabaseService`): `ServiceStoreFake` (SubscriptionStore+SyncStore+
OrderStore — service-тесты строят все три сервиса над одним инстансом), `BotStoreFake`
(embeds `*ServiceStoreFake` + BotStore-поверхность — bot-тесты строят handler и сервисы над
одним инстансом), `SubscriptionRepositoryFake` (embeds `*ServiceStoreFake`, реализует
`WebRepository` — subserver/web/expire-worker), плюс мелкие `ReferralCountSourceFake`,
`ReferralInviteStoreFake`, `AuditLogWriterFake`). Все фейки живут в одном файле
`internal/testutil/testutil.go` (промежуточные `fake_*.go`-файлы слиты обратно
при консолидации). Embedding здесь — композиция тестового графа,
а не запрещённая сборка god-фейка `DatabaseService` из срезов; composite-литералы совместимы,
т.к. Func-поля объявлены на уровне каждого фейка (промоутед — присваиванием).