# Better Stack: мониторинг, дашборды и метрики

Источник: `hip-01 docker` (ID `2288221`, хост `<prod-host>`, команда `t513087`).
Один источник объединяет метрики хоста, Docker-контейнеров и приложения `rs8kvn_bot`, логи всех контейнеров и сигналы активности. Обновлено: 2026-11-02.

## Дашборды

| Дашборд | ID | Назначение |
|-----------|----|------------|
| 🎯 Обзор | 1165127 | KPI, доход, деплой, 5xx — снимок «как дела» |
| 🖥️ Сервер (хост) | 1165134 | CPU/нагрузка, память, подкачка, OOM, диск, иноды, сеть, время работы |
| 🐳 Контейнеры и среда выполнения | 1165133 | По контейнерам: CPU, память, лимиты, PIDs, IO; среда выполнения Go |
| 🤖 Telegram-бот | 1165167 | Обновления по командам, задержка обработчиков и Telegram API |
| 🔌 API и VPN-панель | 1165131 | HTTP-маршруты, 3x-ui, subserver (форматы, 404, кеш) |
| 📊 Подписки и жизненный цикл | 1165129 | Состояния, жизненный цикл, воркеры, биндинги |
| 💰 Платежи и выручка | 1165128 | Выручка по валютам, операции, инциденты платежей |
| 🗄️ База данных и кеш | 1165132 | Запросы, задержка, ошибки по таблицам, пул, размер БД, кеш |

Все дашборды привязаны к источнику `2288221`; фильтры — по меткам, которые реально приходят (`node`, `container_name`, `path`, `format`, `code`).

## ⚠️ Алерты (включены)

Все восемь активны, уведомления отправляются по электронной почте и как push-уведомления текущей команде (`current_team`), политик эскалации нет.

| Алерт | ID | Условие | График |
|---|---|---|---|
| VPN-панель нод недоступна | 2988725001 | `node_up < 1` за 5 мин | Доступность панели ноды (1165131) |
| Приостановленные биндинги подписок | 2988725002 | `subscription_nodes_parked > 0` | Приостановленные биндинги (1165129) |
| Фоновый воркер перезапущен после паники | 2988725003 | `worker_restarts_total` растёт | Перезапуски воркеров (1165129) |
| Ошибки запросов к БД | 2988725004 | > 0.05 ошибок/с за 5 мин | Ошибки запросов к БД по таблицам (1165132) |
| HTTP-ответы 5xx | 2988725005 | > 0.05 5xx/с за 5 мин | Доля HTTP-ответов 5xx (1165127) |
| Файл SQLite слишком большой | 2988725006 | `db_file_bytes > 200 MiB` за час | Размер SQLite (1165132) |
| Воркер синхронизации остановлен | 2988725010 | скорость `subscription_sync_total{result="ok"}` < 0.0005 за 30 мин, серия `ok` | Запуски синхронизации по результату (1165129) |
| Проблема с платёжной интеграцией | 2988725011 | `payment_issues_total` растёт | Проблемы платежей по событиям (1165128) |

Логика отбора: алерт нужен там, где без него о поломке узнаёшь от пользователя. Остальное смотрят глазами.
На момент ревизии 2026-11-02 алерты на `node_up`, `subscription_nodes_parked`, `worker_restarts_total`, `db_file_bytes` и «sync stopped» ещё не могли срабатывать: этих серий не было в прод-сборке `9d04409`. Они заработали после выпуска соответствующего образа.

## Дашборды по экранам

### 🎯 Обзор (1165127)

**Быстрый снимок системы** — подписки, выручка за выбранный диапазон, успешные подтверждения и состояние системы.

- **KPI (число)**: активные подписки / премиум / бесплатные / пробные — текущие гейджи (`active_subscriptions`, `premium_subscriptions`, `free_subscriptions`, `trial_subscriptions`); выручка RUB/USD/EUR за период — сумма подтверждённых оплат за выбранный диапазон (`(maxMerge(value_max) - minMerge(value_min)) / 100`); успешные подтверждения за период — дельта `payment_operations_total{operation=confirm,result=success}`
- **Динамика**: создания / продления — скорость `subscription_creates_total`, `subscription_renewals_total`; CPU контейнера %, горутины Go, нагрузка хоста за 1 мин — быстрый снимок состояния
- **Состояние системы**: `app_info{version,revision}` (единственный способ увидеть устаревший деплой) и доля HTTP-ответов 5xx по `http_requests_total` с числовым `code`

### 🖥️ Сервер (хост) (1165134)

Покрывает сервер, а не только бота. CPU-проценты по контейнерам — на 1165133, здесь агрегаты и состояние хоста.

- **CPU**: нагрузка за 1/5/15 мин — `load1/load5/load15` (`maxMerge(value_max)`); ядра CPU — `logical_cpus` / `physical_cpus`, база для оценки средней нагрузки
- **Память**: использовано / доступно / в кеше — `memory_used_bytes` (серия хоста, без `container_name`), `memory_available_bytes`, `memory_cached_bytes`; подкачка использована / всего — `memory_swap_used_bytes` / `memory_swap_total_bytes`; завершения OOM — `memory_oom_kill_events_total`, любое значение больше нуля означает, что кого-то убили по памяти
- **Диск**: корень использован / свободен — `filesystem_used_bytes` / `filesystem_free_bytes` для `mountpoint='/'`; использовано инодов в корне — `filesystem_inodes_used_ratio`, иноды кончаются раньше места
- **Сеть**: ens3 RX / TX — `network_receive_bytes_total` / `network_transmit_bytes_total` по устройству
- **Система**: время работы — `uptime`

Шум источника: коллектор снимает `filesystem_*` со всех 25+ точек монтирования (tmpfs, overlay-слои, sysfs). В графики попадает только `/`. Если шум мешает — фильтровать `mountpoint` в конфиге коллектора, код приложения тут не участвует.

### 🐳 Контейнеры и среда выполнения (1165133)

**Контейнер.** Все графики разбиты по `label('container_name')` и исключают серию хоста (`label('container_name') != ''`): netbird-client, beszel-agent, beszel, 3xui_app, rs8kvn_bot.

- **Процент CPU** — `cpu_percentage`
- **Использование памяти** — `memory_used_bytes`
- **Лимит памяти контейнера** — `memory_limit_bytes`; рядом с использованием даёт запас до OOM
- **PIDs контейнера** — `pids_count`; утечка форков видна сразу
- **Сеть RX / TX** — `network_in_bytes` / `network_out_bytes`
- **Дисковый IO контейнера** — `block_in_bytes` / `block_out_bytes`, серия `контейнер направление`; рост записи у `rs8kvn_bot` — это WAL SQLite

**Среда выполнения Go.**

- **Горутины** — `go_goroutines`
- **Потоки** — `go_threads`
- **Выделено кучи / используется кучи** — `go_memstats_heap_alloc_bytes` / `go_memstats_heap_inuse_bytes`
- **Циклы GC и время пауз** — `go_gc_duration_seconds_count` / `go_gc_duration_seconds_sum` (скорость)
- **Открытые файловые дескрипторы** — `process_open_fds` / `process_max_fds`
- **Состояние сбора метрик** — `promhttp_metric_handler_requests_total{code}`; 500 здесь = дыра в данных

### 🤖 Telegram-бот (1165167)

**Обновления Telegram.**

- **Обновления по командам / результатам** — `bot_updates_total{command,result}`; `command` ограничен белым списком в `normalizeCommand` (start/help/invite/mysub/del/setplan/send/refstats/v/lastreg/paysupport/terms/refund, остальное → `unknown`), кардинальность под контролем
- **Задержка обработчика обновлений (среднее)** — `bot_update_duration_seconds` по командам

**Telegram API.**

- **Ошибки Telegram API** — `telegram_api_calls_total{result=error}`
- **Вызовы Telegram API по результату** — `telegram_api_calls_total{method,result}`
- **Задержка Telegram API (среднее)** — `telegram_api_duration_seconds`

**HTTP API.**

- **HTTP-запросы по статусу** — по `coalesce(nullIf(label('code'),''), label('status'))`, поэтому график живёт и на старой, и на новой сборке
- **Задержка HTTP-запроса (средняя)** — по `path`

Секция платежей из этого дашборда удалена: деньги живут в 💰 Платежи и выручка, дубль показывал накопленную сумму (`avgMerge(value_avg)` по счётчику) вместо потока.

### 🔌 API и VPN-панель (1165131)

**HTTP API.**

- **HTTP-запросы по статусу** — скорость по `code` (числовой статус, серия `5xx` фильтруется как `code=~"5.."`)
- **HTTP-запросы по пути** — `/sub/:id`, `/i/:code`, `/payment/callback`, `other`. Сканерные и прочие неизвестные пути (`/admin.php`, `/wp-login.php`, `/.env`, …) схлопываются в `other`, кардинальность не растёт (проверено: 3 серии на проде)

**Панель 3x-ui.**

- **Запросы XUI по нодам / результатам** — `xui_requests_total{operation,result,node}`, `operation` = `ресурс.действие` (`clients.add`, `clients.update`, `clients.del`, `clients.traffic`, `clients.get`, `inbounds.get`, `server.status`)
- **Задержка XUI (средняя)** — `xui_request_duration_seconds`
- **Доступность панели ноды** — `node_up{node}` (1/0) по проходам синка

**Subserver.**

- **Получения исходных данных** — `subserver_source_fetch_total{result,format}`
- **Задержка получения исходных данных (средняя)** — `subserver_source_fetch_duration_seconds{result}`
- **Нет элементов** — `subserver_no_items_total`
- **Запросы подписчиков по формату** — `subserver_requests_total{xray|singbox|clash}`
- **Запросы удалённых подписок** — `subserver_not_found_total`: клиенты, у которых остался конфиг удалённой подписки (после массовых `/del` это норма, а не сбой)
- **Сбросы кеша по причине** — `subserver_cache_invalidations_total{reason}`

### 📊 Подписки и жизненный цикл (1165129)

**Активные количества.**

- **Всего / премиум / бесплатные / пробные** — гейджи, пересчитываются каждым 5-минутным проходом синка (раньше обновлялись только на мутациях и показывали 0 после рестарта)

**Операции.**

- **Скорость созданий / продлений / реактиваций** — скорость соответствующих счётчиков
- **Создания / продления / реактивации (за период)** — дельты за диапазон

**Воркеры.**

- **Запуски напоминаний / запуски истечения по результату / запуски синхронизации по результату** — прогоны воркеров; `result="degraded"` = прогон вернул ошибку по части элементов
- **Отправлено напоминаний** (`subscription_reminders_total{window,result}`) / **Отправлено уведомлений о трафике** (`traffic_notifications_total{kind,result}`) — реальные отправки, а не сканы
- **Истёкшие подписки** — `subscriptions_expired_total`, сколько подписок реально отключено
- **Приостановленные биндинги** — `subscription_nodes_parked`
- **Биндинги по статусу** — `subscription_nodes{status}`: очередь провижнинга и её застой
- **Перезапуски воркеров** — `worker_restarts_total{worker}`

**Очистка.**

- **Отозваны осиротевшие клиенты** — `bot_orphaned_clients_revoked_total`
- **Задержка сверки осиротевших клиентов (средняя)** — `reconcile_orphaned_duration_seconds`

### 💰 Платежи и выручка (1165128)

**RUB / USD / EUR.**

- **Подтверждено за интервал (валюта)** — сколько подтверждено в каждом бакете: `(maxMerge(value_max) - minMerge(value_min)) / 100`
- **Выручка (за период)** — сумма за выбранный диапазон тем же выражением

**Операции.**

- **Успешные (по операции) / ошибки (по операции)** — `payment_operations_total`
- **Успешные подтверждения (за период)** — дельта по `operation=confirm,result=success`

**Возвраты.**

- **По валюте** — `payment_amount_cents_total{operation=chargeback}`
- **Возвраты (за период)** — дельта суммы возвратов за диапазон

**Платёжные операции.**

- **Скорость платёжных операций** — скорость по `result`
- **Задержка платёжной операции (средняя)** — `payment_operation_duration_seconds{operation}`
- **Запуски сверки платежей** — `payment_reconcile_total`

**Проблемы.**

- **Проблемы платежей по событиям** — `payment_issues_total{event}` (стабильные имена событий без ID)

### 🗄️ База данных и кеш (1165132)

**База данных.**

- **Скорость запросов** — `db_queries_total` по `result`
- **Задержка запросов к БД (средняя)** — `sumMerge(bucket_sum) / sumMerge(bucket_count)` по операциям
- **Ошибки запросов к БД по таблицам** — `db_queries_total{result=error}` с меткой `table`: адрес проблемы, а не «ошибка запроса» вообще
- **Ожидания пула БД (скорость)** — `db_pool_waits_total` (счётчик)
- **Время ожидания пула БД** — `db_pool_wait_seconds_total` (счётчик), секунды ожидания в секунду
- **Размер SQLite (файл + WAL)** — `db_file_bytes` / `db_wal_bytes`

**Кеш.**

- **Скорость попаданий в кеш / скорость промахов** — `cache_hits_total{cache}` / `cache_misses_total{cache}` для `subscription` и `subserver`; сравнивать как две скорости, не как процент

## Метрики приложения (экспортирует бот)

50 коллекторов в `internal/metrics`.

### Сборка (`app_*`)

- **`app_info{version,revision}`** — шкала, всегда 1: что именно крутится. `revision` — короткий VCS-хэш или ldflag-commit. Единственный способ увидеть со стороны дашборда, что прод крутит старый образ.

### HTTP API (`http_*`)

- **`http_requests_total{method,path,code}`** — счётчик: всего HTTP-запросов (без `/metrics` и статических ресурсов)
  - `code`: **числовой** HTTP-код (`200`, `404`, `503`) — можно фильтровать `label('code') = '503'` или класс через префикс
- **`http_request_duration_seconds{method,path}`** — гистограмма: задержка HTTP-запросов

### Telegram-бот (`bot_*`, `telegram_*`)

- **`bot_updates_total{command,result}`** — счётчик: обработанные обновления бота
  - `result`: `success`, `error`, `rate_limited`
- **`bot_update_duration_seconds{command}`** — гистограмма: время обработки обновления
- **`telegram_api_calls_total{method,result}`** — счётчик: вызовы Telegram Bot API
- **`telegram_api_duration_seconds{method}`** — гистограмма: задержка Telegram Bot API

### Интеграция с панелью 3x-ui (`xui_*`)

- **`xui_requests_total{operation,result,node}`** — счётчик: запросы к панели; `node` — имя настроенной VPN-ноды
  - `operation`: `ресурс.действие` — `clients.add`, `clients.update`, `clients.del`, `clients.traffic`, `clients.get`, `inbounds.get`, `server.status`
  - `result`: `success`, `error`
- **`xui_request_duration_seconds{operation,node}`** — гистограмма: задержка запросов по ноде

### База данных (`db_*`)

- **`db_queries_total{operation,result,table}`** — счётчик: всего запросов к базе данных
  - `table`: имя таблицы из GORM-модели (`subscriptions`, `orders`, …) или `other`. Именно по ней видно, какой запрос падает
- **`db_query_duration_seconds{operation}`** — гистограмма: задержка запросов к базе данных
- **`db_pool_waits_total`** — счётчик: сколько раз вызов ждал свободное соединение с момента старта (`sql.DBStats.WaitCount`)
- **`db_pool_wait_seconds_total`** — счётчик: сколько секунд суммарно ушло на ожидание (`sql.DBStats.WaitDuration`)

Оба — **счётчики** и снимаются с `sql.DBStats` раз в 10 секунд: сборщик добавляет приращение, поэтому повторный сбор ничего не удваивает. Читать через `avgMerge(rate_avg)`. Абсолютное значение смысла не несёт; текущей длины очереди среди метрик нет.

### Кэш (`cache_*`)

- **`cache_hits_total{cache}`** — счётчик: попадания в кэш
  - `cache`: `subscription`, `subserver`
- **`cache_misses_total{cache}`** — счётчик: промахи кэша

### Подписки — шкалы (`*_subscriptions`)

- **`active_subscriptions`** — шкала: текущие активные подписки (любые)
- **`premium_subscriptions`** — шкала: текущие активные платные подписки
- **`free_subscriptions`** — шкала: текущие активные бесплатные подписки
- **`trial_subscriptions`** — шкала: текущие пробные подписки (`telegram_id < 0`, активированные и неактивированные)

### Подписки — операции (`subscription_*`)

- **`subscription_creates_total`** — счётчик: успешные создания подписок за первый раз
- **`subscription_reanimations_total`** — счётчик: отозванные подписки, реактивированные на бесплатном тарифе
- **`subscription_renewals_total`** — счётчик: продления платных подписок, подтверждённые через обратный вызов платежа

Это счётчики уровня процесса; они сбрасываются при перезапуске и не являются долговечной историей бизнеса.

### Подписки — воркеры (`subscription_*`, `reconcile_*`, `bot_orphaned_*`)

- **`subscription_sync_total{result}`** — счётчик: прогоны воркера синхронизации, `result`: `ok` / `degraded` (прогон вернул агрегированную ошибку)
- **`subscription_sync_duration_seconds`** — гистограмма: длительность воркера синхронизации
- **`subscription_expire_total{result}`** — счётчик: прогоны воркера истечения, `result`: `ok` / `degraded` (часть подписок не отключилась)
- **`subscription_expire_duration_seconds`** — гистограмма: длительность работы воркера
- **`subscriptions_expired_total`** — счётчик: сколько подписок реально отключил воркер истечения (не путать с числом прогонов)
- **`subscription_reminder_runs_total`** — счётчик: проверки напоминаний, включая пустые проверки
- **`subscription_reminders_total{window,result}`** — счётчик: попытки отправки напоминаний об истечении; `window` — срок до истечения, `result`: `success` / `error`. Отсутствие строк означает отсутствие подходящих пользователей или отправок, но не обязательно сбой воркера
- **`traffic_notification_runs_total`** — счётчик: проверки трафика, включая пустые проверки
- **`traffic_notifications_total{kind,result}`** — счётчик: попытки отправки уведомлений о трафике; `kind` — тип уведомления (`exhausted` / `re-enabled`), `result`: `success` / `error`. Отсутствие строк означает отсутствие подходящих переходов, но не обязательно сбой воркера
- **`reconcile_orphaned_duration_seconds`** — гистограмма: длительность сверки потерянных клиентов
- **`bot_orphaned_clients_revoked_total`** — счётчик: подписки, отозванные во время сверки

### Привязки подписок и состояние нод (`subscription_nodes*`, `node_up`, `worker_restarts_*`)

- **`subscription_nodes{status}`** — шкала: биндинги `subscription_nodes` по статусам синка (`active`, `pending_add`, `pending_update`, `pending_remove`); обновляется каждым проходом `SyncPendingNodes` (`refreshSyncGauges`)
- **`subscription_nodes_parked`** — шкала: биндинги, запаркованные после исчерпания retry-ладдера (`maxSyncRetries = 10`) или отказа панели; `retry_at` уводится в 9999 год, выход — смена плана или восстановление ноды
- **`node_up{node}`** — шкала: доступность панели ноды по последнему проходу синка (`refreshNodeHealth`, ping активных нод; 1 = панель отвечает)
- **`worker_restarts_total{worker}`** — счётчик: перезапуски фонового воркера после паники (`runSupervised` в `cmd/bot/main.go`); любой рост — повод разобрать стек в логе

### Subserver (`subserver_*`)

- **`subserver_requests_total{format}`** — счётчик: выдачи по форматам (`xray`, `singbox`, `clash`). Нулевые серии публикуются сразу, поэтому «нет данных» означает «нет трафика», а не «метрика не работает»
- **`subserver_not_found_total`** — счётчик: запросы по удалённым/отозванным подпискам (клиент, у которого остался конфиг, продолжает опрашивать ссылку)
- **`subserver_source_fetch_total{result,format}`** — счётчик: загрузки внешних источников
  - `result`: `success`, `error`
  - `format`: `json`, `base64`, `plain`, `unknown`
- **`subserver_source_fetch_duration_seconds{result}`** — гистограмма: задержка загрузки источника
- **`subserver_cache_invalidations_total{reason}`** — счётчик: инвалидации кэша
  - `reason`: `revoked`, `expired`, `status_error`, `not_found`
- **`subserver_no_items_total`** — счётчик: запросы, где не удалось получить элементы подписки ни от одного источника

### Платежи — операции (`payment_operations_*`, `payment_operation_duration_*`)

- **`payment_operations_total{operation,result}`** — счётчик: операции сервиса платежей
  - `operation`: `request`, `confirm`, `cancel`
  - `result`: `success`, `error`
- **`payment_operation_duration_seconds{operation}`** — гистограмма: задержка операций сервиса платежей

### Платежи — сверка (`payment_reconcile_*`)

- **`payment_reconcile_total{result}`** — счётчик: исходы сверки зависших pending-заказов (hourly reconcile в sync worker). Охват — заказы со сроком ссылки в последние 30 дней (с 10-минутным запасом); более старые pending требуют ручной проверки у провайдера
  - `result`: `confirmed_activated`, `confirmed_pending`, `confirmed_unapplied`, `expired`, `provider_error`, `confirm_error`, `expire_error`, `expire_race`, `skipped_no_provider_id`, `skipped_provider_unavailable`, `still_pending`

### Платежи — денежные суммы (`payment_amount_cents_total`)

- **`payment_amount_cents_total{operation,currency}`** — счётчик: денежные суммы в копейках
  - `operation`: `confirmed` (успешный CONFIRMED, только Activated), `chargeback` (CHARGEBACKED на оплаченном заказе)
  - `currency`: поддерживаемые валюты проекта (`RUB`, `USD`, `EUR`, `XTR`)
  - **КРИТИЧНО**: это счётчик суммы в центах (копейках), не количество операций

### Платежи — проблемы (`payment_issues_total`)

- **`payment_issues_total{event}`** — счётчик: операционные проблемы платежей
  - `event`: стабильное имя события без идентификаторов

## Хост и контейнеры (фактические имена коллектора)

Коллектор Better Stack отдаёт **свои** имена метрик: префиксов `node_*`, `container_*`, `host_*` в источнике нет. Запросы с ними вернут пустоту (проверено на живой базе 2026-11-02).

### Контейнеры (`container_name` = `netbird-client`, `beszel-agent`, `beszel`, `3xui_app`, `rs8kvn_bot`)

- **`cpu_percentage{container_name}`** — шкала: процент CPU контейнера
- **`cpu_seconds_total{container_name}`** — счётчик: накопленное CPU-время
- **`memory_used_bytes{container_name}`** — шкала: потребление памяти
- **`memory_limit_bytes{container_name}`** — шкала: лимит памяти
- **`memory_percentage{container_name}`** — шкала: процент от лимита
- **`pids_count{container_name}`** — шкала: число процессов
- **`network_in_bytes{container_name}`** / **`network_out_bytes{container_name}`** — сеть контейнера
- **`block_in_bytes{container_name}`** / **`block_out_bytes{container_name}`** — дисковый IO контейнера
- **`disk_read_bytes_total`**, **`disk_written_bytes_total`**, **`disk_reads_completed_total`**, **`disk_writes_completed_total`** — тоже с `container_name`

Важно: серия `memory_used_bytes` **без** `container_name` — это сам хост. Для контейнеров всегда фильтруй `label('container_name') != ''`, иначе хост попадёт в общий график.

### Хост

- **`load1` / `load5` / `load15`** — шкала: средняя нагрузка (читать через `maxMerge(value_max)` — метрика приходит с несколькими сэмплами на бакет)
- **`logical_cpus`**, **`physical_cpus`** — шкала: ядра, база для оценки нагрузки
- **`memory_total_bytes`**, **`memory_used_bytes`**, **`memory_available_bytes`**, **`memory_cached_bytes`**, **`memory_buffers_bytes`**, **`memory_free_bytes`**, **`memory_active_bytes`**, **`memory_shared_bytes`**, **`memory_percentage`**
- **`memory_swap_total_bytes`**, **`memory_swap_used_bytes`**, **`memory_swap_free_bytes`**, **`memory_swapped_in_bytes_total`**, **`memory_swapped_out_bytes_total`**
- **`memory_oom_kill_events_total`** — счётчик: убийства по OOM; любое значение > 0 требует разбора
- **`filesystem_total_bytes`**, **`filesystem_used_bytes`**, **`filesystem_free_bytes`**, **`filesystem_used_ratio`**, **`filesystem_inodes_total`**, **`filesystem_inodes_used`**, **`filesystem_inodes_free`**, **`filesystem_inodes_used_ratio`** — метки `device`, `filesystem`, `mountpoint`
  - На хосте 25+ точек монтирования (tmpfs, overlay-слои, sysfs, proc). Реальные для наблюдения: `mountpoint='/'` (ext4 на `/dev/sda1`) и `/boot/efi`. Остальное — шум, фильтруй в конфиге коллектора или в запросе.
- **`network_receive_bytes_total`**, **`network_transmit_bytes_total`**, **`network_receive_packets_total`**, **`network_transmit_packets_total`**, **`network_receive_errs_total`**, **`network_transmit_errs_total`**, **`network_transmit_packets_drop_total`** — метка `device` (на проде интерфейс `ens3`)
- **`uptime`**, **`boot_time`** — шкала

### Приложение (стандартные коллекторы)

- **`go_goroutines`**, **`go_threads`**, **`go_memstats_*`**, **`go_gc_duration_seconds_count`**, **`go_gc_duration_seconds_sum`**, **`go_gc_gogc_percent`**, **`go_gc_gomemlimit_bytes`**, **`go_sched_gomaxprocs_threads`**, **`go_info`**
- **`process_resident_memory_bytes`**, **`process_virtual_memory_bytes`**, **`process_cpu_seconds_total`**, **`process_open_fds`**, **`process_max_fds`**, **`process_start_time_seconds`**, **`process_network_receive_bytes_total`**, **`process_network_transmit_bytes_total`**
- **`promhttp_metric_handler_requests_total{code}`**, **`promhttp_metric_handler_requests_in_flight`** — здоровье самого сбора; 500 здесь означает дыру в данных

## Шаблоны запросов

### Счётчики (скорость в секунду)

Для всех `*_total` метрик используй **avgMerge(rate_avg)** для скорости в секунду. Функции `derivativeMerge` в Better Stack нет — старые примеры с ней не работали:

```sql
SELECT
  {{time}} AS time,
  avgMerge(rate_avg) AS "Rate"
FROM {{source}}
WHERE dt BETWEEN {{start_time}} AND {{end_time}}
  AND name = 'payment_operations_total'
  AND label('operation') = 'confirm'
  AND label('result') = 'success'
GROUP BY time
ORDER BY time
```

### Шкалы (текущее значение)

Для шкал используй **avgMerge(value_avg)**:

```sql
SELECT
  {{time}} AS time,
  avgMerge(value_avg) AS "Active"
FROM {{source}}
WHERE dt BETWEEN {{start_time}} AND {{end_time}}
  AND name = 'active_subscriptions'
GROUP BY time
ORDER BY time
```

### Гистограммы (среднее за период)

Перцентили для `*_seconds` гистограмм в Better Stack **не считаются**:
`histogramQuantile(p)`, `quantileMerge(p)(value_quantiles)` и
`quantilePrometheusHistogramArrayMerge(p)(bucket_quantiles)` для любого
квантиля возвращают верхнюю границу последнего бакета (проверено на живой базе
2026-11-02). Корректная статистика — только среднее:

```sql
SELECT
  {{time}} AS time,
  sumMerge(bucket_sum) / sumMerge(bucket_count) AS "Mean"
FROM {{source}}
WHERE dt BETWEEN {{start_time}} AND {{end_time}}
  AND name = 'payment_operation_duration_seconds'
  AND label('operation') = 'confirm'
GROUP BY time
ORDER BY time
```

### Денежные суммы (накопительный счётчик)

`payment_amount_cents_total` — счётчик суммы в минорных единицах. В Better Stack `value_avg` содержит сохранённое значение счётчика; `rate_avg` — скорость по окнам. Для суммы периода используй последний накопительный сэмпл минус первый, а не суммирование сэмплов. Для **счётчиков** то же правило: «сколько за период» = `maxMerge(value_max) - minMerge(value_min)`, а `maxMerge(value_max)` в одиночку — это накопленное с момента рестарта процесса, а не за интервал.

```sql
SELECT
  (maxMerge(value_max) - minMerge(value_min)) / 100 AS "Total Amount"
FROM {{source}}
WHERE dt >= {{start_time}} AND dt < {{end_time}}
  AND name = 'payment_amount_cents_total'
  AND label('operation') = 'confirmed'
  AND label('currency') = 'RUB'
```

Для временного ряда накопленной суммы (не выручки в час):

```sql
SELECT
  {{time}} AS time,
  avgMerge(value_avg) / 100 AS "Cumulative Amount"
FROM {{source}}
WHERE dt >= {{start_time}} AND dt < {{end_time}}
  AND name = 'payment_amount_cents_total'
  AND label('operation') = 'confirmed'
  AND label('currency') = 'RUB'
GROUP BY time
ORDER BY time
```

## Поддержка нескольких серверов

Приложение экспортирует `node=<имя ноды из БД>` для запросов к панели. Это не метка хоста: при нескольких инстансах бота нужна отдельная стабильная метка `host`/`service` в конфигурации коллектора.

Все дашборды готовы к мультисерверности:

- Используй `label('host')` или `label('container_name')` для группировки по серверам
- Агрегированные представления для общей картины (без группировки по хосту)
- Разбивка по хостам для детализации (группировка по хосту, серия = хост)

Второй сервер = второй источник Better Stack; дальше либо агрегаты по выбранным источникам, либо разбивка по фактически присутствующим меткам.

Пример запроса по нескольким хостам:

```sql
SELECT
  {{time}} AS time,
  label('host') AS series,
  avgMerge(value_avg) AS "Active"
FROM {{source}}
WHERE dt BETWEEN {{start_time}} AND {{end_time}}
  AND name = 'active_subscriptions'
GROUP BY time, series
ORDER BY time
```

## Ограничения, проверенные на живой базе

1. **Перцентили не считаются.** `histogramQuantile(p)`, `quantileMerge` и `quantilePrometheusHistogramArrayMerge(p)(bucket_quantiles)` возвращают верхнюю границу последнего бакета для любого квантиля (DB — всегда `0.5`, HTTP — всегда `10`, XUI — всегда `5`). Среднее (`sumMerge(bucket_sum)/sumMerge(bucket_count)`) считается верно: запрос к DB ≈ 0.32 мс, `/sub` ≈ 17.7 мс. Все графики задержки переведены на среднее.
2. **Счётчик читается только через скорость.** `avgMerge(rate_avg)` для «сколько в секунду», `max−min` для «сколько за период». `maxMerge(value_max)` в одиночку — накопленное с рестарта процесса, а не за диапазон.
3. **Пустая серия ≠ ноль.** Prometheus не отдаёт детей `CounterVec` до первого события. Для воркеров и форматов выдачи приложение публикует нулевые серии в `init()`, остальные (платежи, сбросы кеша) появятся после первого события. Графики с `treat_missing_values: zero` показывают ноль, а не разрыв.
4. **`derivativeMerge` отсутствует** в Better Stack, хотя фигурировал в старых записях.
5. **`series_column` обязан совпадать с алиасом в SQL.** Если запрос отдаёт `operation`/`command`, а настройки ждут `series`, легенда пустая, хотя график рисуется. Проверяй пару «алиас в запросе ↔ `series_column`».
6. **RUM-дашборды `Web vitals` (1077180) и `Website analytics` (1077181) удалить через API нельзя** — `remove_dashboard` возвращает 404, хотя они видны в списке. Не наши данные, оставлены как есть.
7. **Условный лейбл — только `coalesce(nullIf(...))`.** `if(label('code') = '', label('status'), …)` возвращает NULL; рабочая форма — `coalesce(nullIf(label('code'), ''), label('status'))`. Алиас не должен совпадать с именем лейбла: иначе самоссылка и NULL в легенде.

## Обслуживание

- **Код метрик**: `internal/metrics/metrics.go`
- **Обратные вызовы GORM**: `internal/metrics/db.go`
- **Тесты**: `internal/metrics/metrics_test.go`, `internal/metrics/db_test.go`

При добавлении новой метрики:
1. Определить в `internal/metrics/metrics.go` через `promauto`
2. Инкрементировать/обновлять в нужном сервисе/обработчике
3. Добавить дымовой тест в `metrics_test.go`
4. Обновить этот файл (`doc/monitoring.md`)
5. Создать график в соответствующем дашборде Better Stack

## История изменений

### 2026-11-02: полная ревизия под аудит

- Дашборды переименованы по домену: `🖥️ Server (host)`, `🐳 Containers & Runtime`, `🤖 Telegram Bot`, `🔌 API & VPN Panel`, `🗄️ Database & Cache`.
- Покрытие расширено с бота на **сервер**: подкачка, завершения OOM, иноды `/`, ядра CPU; контейнеры — CPU/память/лимиты/PIDs/дисковый IO разбиты по `container_name` (раньше усреднялись в одну серию).
- Найдено и исправлено 8 графиков с теми же дефектами, что в первом проходе: три «p95» в активности бота, три почасовых графика выручки в платежах (`value_avg` вместо дельты), старая метка `status` в активности бота, накопительная выручка.
- Добавлены графики: ядра CPU, подкачка, завершения OOM, иноды корня, лимит памяти контейнера, PIDs контейнера, дисковый IO контейнера, циклы и паузы GC, открытые файловые дескрипторы, состояние сбора метрик, HTTP-запросы по пути, сбросы кеша по причине, задержка получения исходных данных, биндинги по статусу, отправленные напоминания, отправленные уведомления о трафике, задержка сверки осиротевших клиентов, задержка платёжной операции, запуски сверки платежей, время ожидания пула БД, вызовы Telegram API по результату.
- Удалены: «Запуски синхронизации» (дубль «Запусков синхронизации по результату»), «Накопленная выручка (за время жизни процесса)» в обзоре, пустая секция «Telegram Bot» в 1165131, секция платежей в 🤖 Telegram Bot (дубль + чтение счётчика как значения), а также починен `series_column` у «Обновлений по командам / результатам».
- Все 8 алертов **включены** (ранее 6 были приостановлены).
- Зафиксированы ограничения Better Stack по перцентилям и чтению счётчиков.

### 2026-10-26: полная реорганизация

- Структура из 7 дашбордов по доменам; добавлена финансовая аналитика; поддержка мультисерверности через метки.
- Удалены старые дашборды: 1164939, 1164943–1164948, пустые RUM (Web vitals, Website analytics).

### 2026-10-26: аудит метрик

- Исправлены запросы по меткам и результатам, а также семантика накопительных счётчиков; удалены дублирующие графики кеша.
- Добавлен раздел активности бота (1165167), графики WAL/пула и метки кеша, `node` для XUI.

### Старые дашборды (удалены)

- Хост + Docker — обзор (1165002), хост (Vector) (942771), Docker (942772)