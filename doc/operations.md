# Operations Guide — rs8kvn_bot

---

## Table of Contents

1. [Quick Reference](#1-quick-reference)
2. [Upgrade](#2-upgrade)
3. [Backup & Restore](#3-backup--restore)
4. [Monitoring](#4-monitoring) (включая [админку](#431-admin-panel) и [фоновые воркеры](#47-фоновые-воркеры-и-notifications_enabled))
5. [Troubleshooting](#5-troubleshooting)
6. [Scaling](#6-scaling)
7. [Security Hardening](#7-security-hardening)
8. [Telegram Stars](#8-telegram-stars)

---

## 1. Quick Reference

### Essential Commands

```bash
# View logs (Docker)
docker logs -f rs8kvn_bot

# View logs (binary)
journalctl -u rs8kvn_bot -f  # if using systemd

# Restart service
docker restart rs8kvn_bot
# or
systemctl restart rs8kvn_bot

# Check health
curl http://localhost:8880/healthz
curl http://localhost:8880/readyz

# Check database
sqlite3 ./data/rs8kvn.db "SELECT COUNT(*) FROM subscriptions;"

# List backups
ls -lh ./data/*.backup*

# Test bot manually
go run ./cmd/bot
# or
./rs8kvn_bot
```

### Configuration Files

| File | Purpose |
|------|---------|
| `.env` | Environment variables (secrets) |
| `data/rs8kvn.db` | SQLite database |
| `data/bot.log` | Application logs (rotated) |
| `data/subserver.log` | Optional `/sub/{id}` access log |
| `internal/database/migrations/` | DB migration SQL files |

---

## 2. Upgrade

### 2.1 Docker (recommended)

**Release status: READY** после фикса `3f6b173` (BEGIN IMMEDIATE) — конкурентные recipient-state writes сериализуются, `go test ./...` зелёный.

Перед обновлением сохраните текущий image tag/digest и убедитесь, что каталог `data/` находится на постоянном диске. Текущий compose-файл использует `latest`; сохраните копию compose и замените `image` на конкретный опубликованный SemVer или commit SHA до `docker compose pull`.

```bash
# 1. Сохранить текущую версию и compose для отката
docker inspect rs8kvn_bot --format '{{.Config.Image}}'
cp docker-compose.yml docker-compose.yml.before-release

# 2. Убедиться, что последний штатный backup свежий; если нет — сделать offline backup.
# См. раздел 3.2. Не копировать DB-файл на работающем сервисе.
ls -lt ./data/rs8kvn.db.backup.*

# 3. Установить в docker-compose.yml конкретный SemVer или commit SHA вместо latest
${EDITOR:-vi} docker-compose.yml
docker compose pull
docker compose up -d --no-deps rs8kvn_bot

# 4. Задайте METRICS_TOKEN в окружении, если защита метрик включена.
# Проверить health, readiness, метрики и логи
docker inspect rs8kvn_bot --format '{{.State.Health.Status}}'
curl -fsS http://127.0.0.1:8880/healthz
curl -fsS http://127.0.0.1:8880/readyz
curl -fsS -H "Authorization: Bearer ${METRICS_TOKEN}" http://127.0.0.1:8880/metrics | grep -E 'app_info|db_pool_wait|subserver_not_found|subscription_(renewals|reanimations)_total|xui_requests_total'
docker logs --since 10m rs8kvn_bot
```

### Проверка метрик после rollout

`/metrics` должен отдавать HTTP 200. После запуска проверьте наличие `app_info` (там `version` и `revision` — сравните с ожидаемым коммитом), `db_pool_waits_total`, `db_pool_wait_seconds_total`, `subscription_renewals_total`, `subscription_reanimations_total` и XUI-метрик с label `node`. Counter series могут появляться только после соответствующего события; отсутствие конкретной серии сразу после рестарта не является доказательством ошибки.

Перед деструктивными rebuild-миграциями (026, 027, 032, 033, 034) приложение само снимает копию файла БД: `<db>.pre-migration.<version>.<timestamp>` рядом с основной БД (после `wal_checkpoint(TRUNCATE)`). Если миграция упала и схема осталась частично применённой, эта копия — точка восстановления; штатный бэкап её не заменяет, потому что делается раз в сутки.

Журнал аудита обрезается суточным обслуживанием после бэкапа: строки старше срока хранения удаляются пачками по 1000 (`DailyMaintenance`). **Платёжные события `payment_confirmed` и `payment_auto_refunded` не удаляются никогда:** по ним авто-возврат отличает дубль charge от денег за уже оказанную услугу (`autoRefundStarsCharge`), и потеря этой записи открыла бы возврат по оплаченной услуге. Срок задаётся `AUDIT_LOG_RETENTION_DAYS` (дней), по умолчанию **180 — полгода**; `0` означает значение по умолчанию, отрицательные отвергаются при старте, верхняя граница — 3650 (10 лет). Файл БД при этом не уменьшается — SQLite переиспользует освобождённые страницы; для фактического сжатия нужен ручной `VACUUM` в окне обслуживания (блокирует писателя и требует свободного места ~размер БД). Размеры файла и WAL видны в `db_file_bytes` / `db_wal_bytes`.

`db_pool_waits_total` и `db_pool_wait_seconds_total` — counters, накопленные значения с момента старта процесса. Для оценки нагрузки сравнивайте изменение между scrape, а не абсолютное значение. Метрики подписок и платежей process-local, сбрасываются при рестарте и не заменяют базу данных/audit log.

Проверьте Better Stack после первого scrape и убедитесь, что новый XUI label идентифицирует VPN-ноду. Он не идентифицирует экземпляр приложения; агрегация нескольких bot hosts требует отдельного стабильного host/source label на стороне collector.

База SQLite хранит состояние. Перед релизом проверьте свежесть штатного backup в `data/`; если копии нет — остановите сервис и сделайте offline backup по разделу 3.2. Не копируйте только `rs8kvn.db` во время работы: committed data может находиться в WAL. Commit `4f14de5` не содержит schema migration; запуск включает WAL mode.

**Откат:** верните сохранённый `docker-compose.yml` с предыдущим image tag и выполните `docker compose pull && docker compose up -d --no-deps rs8kvn_bot`. Повторно проверьте health и readiness.

**Схема миграции 042 (`broadcasts.idempotency_key`).** В отличие от прежних релизов, этот релиз **меняет схему**: миграция 042 добавляет колонку `idempotency_key` и уникальный индекс `idx_broadcasts_idempotency_key` (backfill `legacy:<id>`). Старый бинарник на schema 42 не стартует (`runMigrations` отклоняет `version > maxEmbeddedVersion`), поэтому простой откат image без отката схемы невозможен. Точная процедура:

```bash
# 1. Бэкап (offline или WAL-safe, раздел 3.2) — обязателен
#    ls -lt ./data/rs8kvn.db.backup.*     # штатный суточный
# 2. Остановить сервис
docker compose stop rs8kvn_bot
# 3. Откатить схему только внутренним down миграции 042 (drop index + drop column).
#    Отдельного CLI у мигратора нет: используйте сохранённый бинарник текущей
#    версии и проверенное вспомогательное средство из §2.2 (или SQL выше:
#    DROP INDEX IF EXISTS idx_broadcasts_idempotency_key;
#    ALTER TABLE broadcasts DROP COLUMN idempotency_key;
#    UPDATE schema_migrations SET version = 41, dirty = 0;)
# 4. Убедитесь, что версия схемы = 41: SELECT version, dirty FROM schema_migrations;
# 5. Запустить старый image тега, с которого шёл апгрейд
docker compose up -d --no-deps rs8kvn_bot
```

Down-миграция 042 (drop index + drop column) покрыта тестом
`TestMigration_042_BackfillsAndUniquesBroadcastIdempotencyKeys`: он делает
`up 42 → down 41`, проверяет версию/`dirty=0` и отсутствие колонки. Если
откат схемы не нужен (релиз принимается) — бэкап всё равно обязателен:
колонка невосстановима без него.

Это перезапуск одного экземпляра, не zero-downtime rollout. Не запускайте одновременно два процесса бота с одной SQLite БД или Telegram token.

Для commit `4f14de5`: отправить изменения в `main`, дождаться зелёного CI (tests/race, `go vet`, build, lint; для tag — gosec), затем создать `vX.Y.Z` tag. GitHub Actions публикует production image только по `v*` tags. Не деплоить `dev` или локальный образ напрямую.

На production-хосте убедиться, что каталог `data/` доступен на запись UID контейнера `1000`; WAL создаёт рядом с БД файлы `-wal`/`-shm`. Ручная миграция схемы для этого релиза не требуется.

### 2.2 Binary (manual build)

```bash
# 1. Получить опубликованный тег из Git
git fetch --tags origin
git checkout vX.Y.Z

# 2. Собрать бинарный файл
go build -ldflags="-s -w -X main.version=$(git describe --tags --abbrev=0) -X main.commit=$(git rev-parse --short HEAD) -X main.buildTime=$(date -u +'%Y-%m-%dT%H:%M:%SZ')" -o rs8kvn_bot ./cmd/bot
```

### 2.3 Database Migrations

Migrations run automatically on startup. If migration fails:
- Bot logs error and exits (fatal)
- Database remains in previous state (safe)
- Check `data/rs8kvn.db` integrity

**Before upgrading a database that is below migration 034:** that migration
rebuilds `orders` with `ON DELETE CASCADE` and deliberately aborts when orphaned
orders exist (left behind by admin `/del` in the FK-off era). On a real
pre-034 snapshot all 19 orders were orphans and the bot refused to start,
leaving `schema_migrations` dirty. Check and clean first:

```bash
sqlite3 data/rs8kvn.db "select max(version), sum(dirty) from schema_migrations;"
sqlite3 data/rs8kvn.db "select count(*) from orders
  where subscription_id not in (select id from subscriptions);"
# До миграции 039 история платежей существует только в orders (audit_log
# создаётся в 039 пустой), поэтому удалять строки можно ТОЛЬКО после
# подтверждения offline backup из раздела 3.2.
# orphans > 0 → backup подтверждён → удалите их (они указывают на уже
# удалённые подписки), затем позвольте боту мигрировать:
sqlite3 data/rs8kvn.db "delete from orders
  where subscription_id not in (select id from subscriptions);"
```

A dirty database left by the aborted run needs `schema_migrations` reset to the
last clean version before retrying:

```bash
sqlite3 data/rs8kvn.db "update schema_migrations set version = 33, dirty = 0;"
```

**Manual migration:**
```bash
# Apply migrations using golang-migrate CLI
migrate -path internal/database/migrations -database "sqlite3://data/rs8kvn.db" up
```

**Rollback migration:**
```bash
migrate -path internal/database/migrations -database "sqlite3://data/rs8kvn.db" down 1
```

---

## 3. Backup & Restore

### 3.1 Automatic Backups

**Configured:**
- **Schedule:** Daily at 03:00 (config `DefaultBackupHour`)
- **Retention:** 30 rotated backup files (`config.DefaultBackupRetention`)
- **Location:** Same directory as database (`./data/`). The scheduler keeps 30 rotated backup files by default.
- **Naming:** `rs8kvn.db.backup.YYYYMMDD_HHMMSS`

**What gets backed up:**
- WAL checkpoint executed first → consistent snapshot
- Full copy of `rs8kvn.db`
- Not compressed (fast restore)

### 3.2 Manual Backup

```bash
# There is no standalone backup CLI. For a manual backup, stop the bot
# (or otherwise ensure no writes are in progress), checkpoint WAL, then copy:
sqlite3 ./data/rs8kvn.db "PRAGMA wal_checkpoint(TRUNCATE);"
cp --preserve=mode,timestamps ./data/rs8kvn.db ./data/backup.manual
chmod 600 ./data/backup.manual
```

### 3.3 Restore from Backup

```bash
# Run the restore in a subshell that stops on any error.
(
set -e
# 1. Stop bot
docker stop rs8kvn_bot

# 2. Preserve the DB and any sidecars together, including committed WAL data.
#    The unique directory prevents overwriting an earlier safety copy.
saved_dir=$(mktemp -d ./data/before-restore.XXXXXXXX)
saved_db="$saved_dir/rs8kvn.db"
mv ./data/rs8kvn.db "$saved_db"
for suffix in -wal -shm; do
  if [ -e "./data/rs8kvn.db${suffix}" ]; then
    mv "./data/rs8kvn.db${suffix}" "${saved_db}${suffix}"
  fi
done

# 3. Only after preserving the original set, remove target-name sidecars.
rm -f ./data/rs8kvn.db-wal ./data/rs8kvn.db-shm

# 4. Copy backup over
cp ./data/rs8kvn.db.backup.20260417_030000 ./data/rs8kvn.db

# 5. Fix permissions (if needed)
chown 1000:1000 ./data/rs8kvn.db  # Docker user
# or chown current-user if running binary

# 6. Verify the restored copy BEFORE starting the bot
sqlite3 ./data/rs8kvn.db "PRAGMA integrity_check;"  # must print: ok
sqlite3 ./data/rs8kvn.db "SELECT COUNT(*) FROM subscriptions;"

# 7. Start bot
docker start rs8kvn_bot
)
```

**Verify:**
```bash
docker logs rs8kvn_bot | grep -i "database initialized"
```

> Note: automatic backups are integrity-checked on creation
> (`PRAGMA integrity_check` + read of the `subscriptions` table). A copy that
> fails verification is kept as `rs8kvn.db.backup.corrupt` (never deleted
> silently) and the previous good backup stays in place — see `rs8kvn.log`
> for the Warn entry with the reason.

### 3.4 Off-site Backups (recommended)

Currently backups are local only. For production, configure remote storage:

**Options:**
1. **S3-compatible** (MinIO, Backblaze B2, AWS S3):
   ```bash
   # Sync to S3 daily (cron)
   aws s3 cp ./data/rs8kvn.db.backup.* s3://your-bucket/backups/ --storage-class STANDARD_IA
   ```

2. **rsync to remote server:**
   ```bash
   rsync -avz ./data/rs8kvn.db.backup.* user@remote:/backup/rs8kvn/
   ```

3. **Encrypted backup** (GPG):
   ```bash
   gpg --symmetric --cipher-algo AES256 -o backup.gpg ./data/rs8kvn.db.backup
   ```

---

## 4. Monitoring

### 4.1 Health Checks

**Endpoints** (port 8880):

| Endpoint | Description | Success | Failure |
|----------|-------------|---------|---------|
| `GET /healthz` | Liveness: DB ping | 200 | 503 |
| `GET /readyz` | Readiness: БД + доступность VPN-нод (`nodes`: Degraded при частичной, 503 при полной недоступности) | 200 | 503 |

**Usage:**
```bash
curl -f http://localhost:8880/healthz || echo "DOWN"
curl -f http://localhost:8880/readyz || echo "NOT READY"
```

**Kubernetes probes:**
```yaml
livenessProbe:
  httpGet:
    path: /healthz
    port: 8880
  initialDelaySeconds: 30
  periodSeconds: 10

readinessProbe:
  httpGet:
    path: /readyz
    port: 8880
  initialDelaySeconds: 5
  periodSeconds: 5
```

### 4.2 Heartbeat

If `HEARTBEAT_URL` configured, bot POSTs `{}` every `HEARTBEAT_INTERVAL` seconds (default: 300s).

**Verify:**
```bash
# Check recent heartbeat in logs
docker logs rs8kvn_bot 2>&1 | grep "Heartbeat sent"

# Monitor endpoint (UptimeRobot, healthchecks.io)
# Provide URL: http://your-host:8880/healthz
```

### 4.3 Subscription Access Log

If `SUBSERVER_ACCESS_LOG` is set, the bot appends every `/sub/{id}` request to that file as a space-separated line (no zap-console encoding, no message/caller/field keys). Fields are separated by spaces; values containing spaces are wrapped in double quotes. Access log writes are buffered asynchronously so disk I/O does not block subscription responses. If the file cannot be opened, the bot continues without the access log and writes an error to the main application log. Each line contains, space-separated:

- `timestamp` — request time in UTC (`2006-01-02T15:04:05.000Z0700`)
- `method` — HTTP method (e.g. `GET`)
- `request_uri` — full request URI (e.g. `/sub/{id}`)
- `status_code` — response status code
- `success/total` — upstream source fetch stats (e.g. `3/5`), or `-` if no sources were queried
- `client_ip` — client IP address
- `X-Hwid`, `X-Device-Os`, `X-Ver-Os`, `X-Device-Model`, and `User-Agent` request headers (sanitised: CR/LF/TAB replaced with spaces)

The main application log records an error message when this access log cannot be opened. To disable it, set `SUBSERVER_ACCESS_LOG` to an empty value and restart the bot.

**Троттлинг «Subscription not found».** Клиент, у которого остался конфиг удалённой подписки, продолжает опрашивать `/sub/{id}` — после массовых `/del` это штатное состояние, а не сбой. Каждый такой запрос считается в `subserver_not_found_total`, а в лог попадает только первая пара `sub_id + client_ip` за час (WARN), остальные — уровнем DEBUG (при `LOG_LEVEL=info` их нет вовсе). Реализация: `utils.IntervalGate` (`internal/utils/gate.go`), карта чистится при достижении 4096 записей. Раньше такие запросы писали WARN и ERROR на каждый вызов: одна мёртвая подписка давала ~719 строк в сутки.

### 4.3.1 Admin panel

Локальная админка (`package admin`) — отдельный слушатель, отдельный токен.
Публичный веб-сервер (`WEB_SERVER_PORT`, по умолчанию 8880) маршрут `/admin`
не обслуживает вообще.

```
ADMIN_LISTEN=127.0.0.1:8881   # host:port, по умолчанию loopback
ADMIN_TOKEN=                  # пусто = панель выключена целиком
```

- Пустой `ADMIN_TOKEN` — панель не стартует: слушателя нет, атаковать нечего.
- Токен передаётся заголовком `Authorization: Bearer <ADMIN_TOKEN>`; SPA хранит
  его в `sessionStorage` вкладки и не пишет в cookie.
- `ADMIN_LISTEN` обязан отличаться по порту от `WEB_SERVER_PORT`; при старте на
  не-loopback адресе бот пишет WARN — панель не рассчитана на публичный доступ.
- Удалённый доступ — только через SSH-туннель:
  `ssh -L 8881:127.0.0.1:8881 <host>`, затем `http://127.0.0.1:8881/admin/`.
- В Docker панель по умолчанию недостижима: compose публикует только 8880, а
  `ADMIN_LISTEN=127.0.0.1:8881` — это loopback контейнера, куда DNAT
  опубликованного порта не доходит. Проверено на живом Docker: при таком
  бинде TCP-соединение через пользовательский прокси *открывается* (ошибки
  `connection refused` не будет), но ни один байт до панели не доходит — в
  браузере это пустой ответ. Нужны оба шага: раскомментировать
  `127.0.0.1:8881:8881` и `ADMIN_LISTEN=0.0.0.0:8881` в `docker-compose.yml`.
  WARN про не-loopback адрес в этом режиме ожидаем: публикация ограничена
  loopback хоста, снаружи — тот же SSH-туннель.
- Разработка без бота: `make admin-serve` поднимает только панель на копии
  `data/rs8kvn.db` (цель = `go run ./tools/adminserve -seed`). Клиентов
  узлов в этом режиме нет, внешние вызовы ничего не делают: боевые панели
  харнесс не трогает. Гейты перед коммитом — `make check`; бандл `admin/dist`
  коммитится, его свежесть проверяют CI-джоба `Admin Bundle Is Fresh` и
  pre-commit-хук из `lefthook.yml`.

  Ключи командной строки `tools/adminserve`:

  | Ключ | По умолчанию | Что делает |
  |---|---|---|
  | `-addr` | `config.DefaultAdminListen` (`127.0.0.1:8881`) | адрес слушателя панели |
  | `-token` | `admin` | bearer-токен панели (`Authorization: Bearer <token>`) |
  | `-db` | `data/rs8kvn.db` | исходная база для копии; игнорируется с `-empty` |
  | `-out` | `/tmp/rs8kvn-admin-dev.db` | одноразовая копия, которую читает и пишет панель |
  | `-seed` | выкл. | минимальный сид (3 подписки, нода, товар, рассылка), только если подписок нет |
  | `-empty` | выкл. | старт с пустой базы вместо копии; лежалый `-out`-файл стирается |
  | `-demo` | выкл. | щедрый выдуманный датасет для UI-тестов (см. ниже); лучшая связка — `-empty -demo` |

  Типичные прогоны:

  ```bash
  # как в make admin-serve: копия реальной базы + минимальный сид
  go run ./tools/adminserve -addr 127.0.0.1:8885 -token admin -seed

  # пустая база + щедрый датасет (tools/adminserve/demo.go): 3 ноды (одна
  # выключенная), товары в двух валютах, 17 подписок со всеми статусами,
  # разбросом сроков и масок напоминаний, 12 оплат за 45 дней, 4 рассылки
  # с полным delivery_report, триал-запросы с выраженным топ-IP, инвайты, аудит
  go run ./tools/adminserve -empty -demo -addr 127.0.0.1:8885 -token admin
  ```

  `-demo` идемпотентен: вставки деградируют мягко (`INSERT OR IGNORE`,
  `WHERE NOT EXISTS`), конфликты с существующими строками — только Warn в лог,
  поэтому датасет можно накатывать повторно и поверх копии реальной базы.
  Событие готовности — строка `ADMIN_READY` в логе: по ней скрипты ждут старта.

Права и правила зафиксированы в `doc/adr/0002-admin-panel-contract.md`:
панель меняет конфигурацию (планы, продукты, ноды, привязки, инвайты, черновики
рассылок), но не состояния — статусы подписок, заказов и синка двигает только
бот. Подписки доступны в трёх операциях через сервисы, заказы, привязки узлов и
журнал аудита — только чтение. Механика и конвенции кода: `admin/AGENTS.md`.

Сборка фронтенда (`admin/dist` коммитится, встраивается через `go:embed`):

```bash
cd admin && npm install && npm run build   # dist/ -> go build
```

### 4.4 Logs

**Location:** `./data/bot.log` (rotated: max 10MB × 2 backups, 14-day age limit)

**Log rotation:**
- Daily rotation at midnight (if using lumberjack)
- Manual rotation: `kill -USR1 <pid>` (not currently configured)
- Or via logrotate (system):

```conf
# /etc/logrotate.d/rs8kvn_bot
./data/bot.log {
    daily
    rotate 2
    compress
    missingok
    notifempty
    copytruncate
}
```

**Log levels:** Set `LOG_LEVEL=debug` for verbose, `info` for production.

**View logs:**
```bash
# Follow (zap console format)
tail -f ./data/bot.log

# Search errors
grep '"level":"error"' ./data/bot.log

# Last 100 lines
tail -n 100 ./data/bot.log
```

### 4.5 Sentry

If `SENTRY_DSN` configured, errors and panics are reported automatically.

**Features:**
- Release tracking (`rs8kvn_bot@<version>`)
- Performance traces sampled at 10% by the built-in logger configuration
- Stack traces on panic

**Test:**
```bash
# Trigger test panic (temporary)
kill -ABRT <pid>
# Check Sentry dashboard for new issue
```

### 4.6 Prometheus Metrics

The bot exposes a `/metrics` endpoint on the same port as health checks (default 8880).

**Endpoint:** `GET /metrics`

Если задан `METRICS_TOKEN`, эндпоинт требует `Authorization: Bearer <token>` (иначе 401). Пустое значение оставляет эндпоинт открытым для локального scrape; при публичном порту токен обязателен — метрики раскрывают имена нод и объёмы. Метка `path` нормализуется: известные маршруты и `/sub/:id`, `/i/:code`, всё прочее схлопывается в `other`, чтобы сканеры не создавали новые серии.

**Результат аудита (2026-08-26):**

Цель — держать только метрики, по которым есть алерт, SLO или оперативное действие. Сейчас объявлено 50 прикладных collector-ов (без стандартных `go_*`, `process_*` и `promhttp_*`); это ещё приемлемо, но часть из них имеет невысокую диагностическую ценность. Платёжные метрики в целом добавлены правильно: отсутствуют user/order/provider ID labels, а суммы нормализуются до копеек и валюты.

**Рекомендуемый обязательный набор:**

- `http_requests_total`, `http_request_duration_seconds` — трафик, ошибки и latency API;
- `bot_updates_total`, `bot_update_duration_seconds` — основной пользовательский канал;
- `xui_requests_total`, `xui_request_duration_seconds` — доступность и latency VPN-панелей;
- `db_queries_total{operation,result,table}`, `db_query_duration_seconds` — ошибки/замедление SQLite; метка `table` адресует виновника;
- `db_pool_waits_total`, `db_pool_wait_seconds_total` — ожидания свободного соединения (counters, читать через `increase`);
- `active_subscriptions` — все активные подписки;
- `premium_subscriptions` — активные оплаченные Premium-подписки;
- `free_subscriptions` — активные бесплатные подписки;
- `trial_subscriptions` — активные trial-подписки; отозванные/неактивные отдельно не считаются;
- `subscription_sync_total{result}`, `subscription_sync_duration_seconds`, `bot_orphaned_clients_revoked_total` — целостность VPN-доступа; `result="degraded"` — прогон вернул ошибку по части биндингов;
- `subscription_expire_total{result}`, `subscriptions_expired_total` — прогоны экспирации и число реально отключённых подписок;
- `app_info{version,revision}` — какая ревизия сейчас в проде; без неё «поведение поменялось» не отличить от «крутится старый образ»;
- `node_up{node}` — доступность панели каждой нодой по последнему проходу синка (1/0); алерт на `== 0` включён;
- `subscription_nodes{status}`, `subscription_nodes_parked` — состояние биндингов по статусам синка; рост `parked` означает, что пользователи на этих нодах не провижены;
- `worker_restarts_total{worker}` — перезапуски фонового воркера после паники; любой рост — повод разобрать стек в логе;
- `payment_reconcile_total{result}` — исходы сверки зависших pending-заказов (`confirmed_activated`, `expired`, `provider_error`, …); Сверка охватывает только заказы со сроком ссылки в последние 30 дней относительно границы с 10-минутным запасом; более старые pending-заказы требуют ручной проверки у провайдера.
- `payment_operations_total`, `payment_operation_duration_seconds`, `payment_amount_cents_total`, `payment_issues_total` — платёжная воронка и инциденты;

**Второстепенные:** cache hit/miss, Telegram API latency, subserver fetch детализация, worker run/latency и ожидания пула полезны для расследований, но не требуют обязательных алертов.

**Алерты включены (Better Stack, 2026-11-02).** Восемь порогов, уведомления email + push на текущую команду:

| Алерт | Условие | Источник |
|---|---|---|
| VPN node panel is down | `node_up < 1` за 5 мин | Node panel availability |
| Parked subscription bindings | `subscription_nodes_parked > 0` | Parked bindings |
| Background worker restarted after panic | рост `worker_restarts_total` | Worker restarts |
| Sync worker stopped | rate `subscription_sync_total{result="ok"}` < 0.0005 за 30 мин | Sync runs by result |
| Database query errors | > 0.05/с за 5 мин | DB Query Errors by Table |
| HTTP 5xx responses | > 0.05/с за 5 мин | HTTP 5xx rate |
| SQLite file too large | `db_file_bytes > 200 MiB` за час | SQLite size |
| Payment integration issue | рост `payment_issues_total` | Payment issues by event |

Принцип отбора: алерт ставится только там, где без него о поломке узнаёшь от пользователя. Всё остальное смотрят глазами на дашбордах (карта — `doc/betterstack-dashboards.md`).

**Ограничения хранилища (проверено на живой базе):** перцентили не считаются — `histogramQuantile`/`quantileMerge`/`quantilePrometheusHistogramArrayMerge` возвращают верхнюю границу бакета для любого квантиля; среднее считается через `sumMerge(bucket_sum)/sumMerge(bucket_count)`. Counters читаются только через `avgMerge(rate_avg)` (в секунду) или `max−min` (за период). Имена хостовых и контейнерных метрик — без префиксов `node_*`/`container_*`.

**Шум коллектора:** `filesystem_*` снимается со всех 25+ точек монтирования (tmpfs, overlay-слои, sysfs). В графики попадает только `/`; если объём мешает — фильтровать `mountpoint` в конфигурации коллектора (код приложения не участвует).

**Кандидаты на удаление или исправление:**

1. `db_pool_open`, `db_pool_in_use`, `db_pool_idle` удалены: при пуле из 4 соединений и WAL они почти не дают новой информации. Ожидания пула оставлены — и как **counters** (`_total`), а не gauges: накопленное значение читается только через `increase()`.
2. `subscription_reminder_runs_total` и `subscription_expire_total` оставлены только как контроль запуска фоновых workers; обязательные алерты на них не нужны.
3. Детальные cache hit/miss duration-метрики удалены, чтобы не дублировать HTTP latency.
4. В документации используется фактическое имя `payment_amount_cents_total`.

**Labels:**

- Оставить bounded labels: `code` (числовой, сделан), `method`, нормализованный route, `result`, `operation` (формат `ресурс.действие`), `table` (из GORM-схемы), `currency`, `event`, `window`, `format`, `cache`, `target`.
- Для HTTP желательно перейти от ручного `normalizePath` к router route pattern, чтобы новые динамические endpoints не создавали series по ID. Текущая нормализация покрывает только `/i/*` и `/sub/*`.
- Не добавлять `telegram_id`, `user_id`, `order_id`, `subscription_id`, `provider_payment_id`, URL, payload, username или payment URL: это unbounded/high-cardinality и потенциально PII.
- Для платежей полезно добавить только bounded `provider` (сейчас фактически всегда Platega) и, если появятся провайдеры, `payment_provider` в `payment_operations_total` и `payment_operation_duration_seconds`. Не добавлять `payment_method`, если его набор/значения не зафиксированы и он не нужен для отдельного алерта.
- Для `payment_operations_total` стоит различать bounded результаты `success`, `error`, `disabled`, `idempotent`, `manual_review`, `expired`, `rejected`; это даст воронку без IDs. Отдельный `payment_issues_total{event}` уже подходит для ручного разбора.
- `currency` допустима только при allowlist ISO-кодов; текущая нормализация регистра правильна, но желательно явно ограничить неожиданные значения.

**Минимальные платёжные запросы:**

```promql
# Ошибки платёжных операций
sum by (operation) (rate(payment_operations_total{result="error"}[15m]))

# Конверсия request → confirm (приближённо, по успешным операциям)
sum(rate(payment_operations_total{operation="confirm",result="success"}[1h]))
/
sum(rate(payment_operations_total{operation="request",result="success"}[1h]))

# Подтверждённый оборот за сутки в копейках
sum by (currency) (increase(payment_amount_cents_total{operation="confirmed"}[24h]))

# Chargeback amount rate (доля подтверждённого оборота, возвращённая через chargeback)
sum(rate(payment_amount_cents_total{operation="chargeback"}[24h]))
/
sum(rate(payment_amount_cents_total{operation="confirmed"}[24h]))
```

> Важно: суммы — counters, поэтому для оборота используйте `increase`, а не текущее значение. Для денежных алертов полезно дополнительно иметь в логах/БД точную детализацию; Prometheus не должен становиться платёжным ledger.

**Key metrics:**

| Metric | Type | Labels | Description |
|--------|------|--------|-------------|
| `http_requests_total` | Counter | method, path, code | Application HTTP requests; `/metrics` and `/static/*` excluded; `code` — числовой статус |
| `http_request_duration_seconds` | Histogram | method, path | Application HTTP latency; `/metrics` and `/static/*` excluded |
| `premium_subscriptions` | Gauge | — | Текущее количество активных оплаченных Premium-подписок |
| `bot_updates_total` | Counter | command, result | Bot updates processed (success/error/rate_limited) |
| `bot_update_duration_seconds` | Histogram | command | Bot update processing time |
| `cache_hits_total` / `cache_misses_total` | Counter | cache | Cache hit/miss (subscription, subserver) |
| `xui_requests_total` | Counter | operation, result, node | Live 3x-ui request count |
| `xui_request_duration_seconds` | Histogram | operation, node | Live 3x-ui request duration |
| `bot_orphaned_clients_revoked_total` | Counter | — | Orphaned subscriptions revoked during reconciliation |
| `subserver_requests_total` | Counter | format | Subscription responses delivered by format (`xray`, `singbox`, `clash`; нулевые серии публикуются в `init()`) |
| `subserver_source_fetch_total` | Counter | result, format | Upstream source fetch results (success/error by format) |
| `subserver_source_fetch_duration_seconds` | Histogram | result | Upstream source fetch duration |
| `subserver_cache_invalidations_total` | Counter | reason | Cache invalidations by reason |
| `subserver_no_items_total` | Counter | — | Requests returning no items |
| `payment_operations_total` | Counter | operation, result | Payment request/confirm/cancel attempts by outcome |
| `payment_operation_duration_seconds` | Histogram | operation | Payment service operation latency |
| `payment_amount_cents_total` | Counter | operation, currency | Monetary amounts in cents by outcome (`confirmed`, `chargeback`) — watch for chargeback totals vs confirmed |
| `payment_issues_total` | Counter | event | Payment incidents requiring investigation or operator attention (`callback_unauthorized`, `unknown_provider_id`, …) |
| `payment_reconcile_total` | Counter | result | Stale pending order sweep outcomes (`confirmed_activated`, `confirmed_pending`, `expired`, `provider_error`, `confirm_error`, `expire_error`, `expire_race`, `skipped_no_provider_id`, `still_pending`, …) |
| `node_up` | Gauge | node | Node panel availability from the sync health probe (1 = up) |
| `subscription_nodes` | Gauge | status | Subscription node bindings by sync status |
| `subscription_nodes_parked` | Gauge | — | Bindings parked after exhausted retries or a panel refusal |
| `worker_restarts_total` | Counter | worker | Background worker restarts after a recovered panic |

Для примеров ниже задайте `METRICS_TOKEN` в окружении оператора. Если токен пуст, авторизация не требуется. Передайте такое же значение Prometheus через защищённый файл секрета, доступный процессу Prometheus; не храните токен в репозитории. Для открытого endpoint удалите блок `authorization` из конфигурации scrape.

**Prometheus scrape config:**
```yaml
scrape_configs:
  - job_name: 'rs8kvn_bot'
    static_configs:
      - targets: ['localhost:8880']
    metrics_path: /metrics
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/secrets/rs8kvn_metrics_token
```

**Дашборды и алерты:** Better Stack (источник `hip-01 docker`, ID `2288221`), карта из 8 дашбордов и 8 включённых алертов — в `doc/betterstack-dashboards.md`. Grafana не используется: метрики, логи и аптайм уже в одном сервисе, отдельный стек для приложения такого размера не нужен.

Полезные запросы (PromQL-совместимые формулировки; в Better Stack те же идеи выражаются через `avgMerge(rate_avg)`):
- HTTP error rate: `sum(rate(http_requests_total{code=~"5.."}[5m])) / sum(rate(http_requests_total[5m]))`
- Bot error rate: `rate(bot_updates_total{result="error"}[5m])`
- XUI latency: только среднее — `sum(rate(xui_request_duration_seconds_sum[5m])) / sum(rate(xui_request_duration_seconds_count[5m]))`; `histogram_quantile` на хранилище Better Stack не работает
- Active subscriptions: `active_subscriptions`
- Устаревший деплой: проверить наличие `app_info{revision="<expected-commit-sha>"}` для ожидаемого коммита

### 4.7 Фоновые воркеры и NOTIFICATIONS_ENABLED

Воркеры запускаются в `startBackgroundWorkers` (`cmd/bot/main.go`), каждый — под `runSupervised` (паника → перезапуск, счётчик `worker_restarts_total{worker}`):

| Воркер | Период | Что делает |
|---|---|---|
| DB pool metrics collector | 10 с | `db_pool_*`, `db_file_bytes`, `db_wal_bytes` |
| Orphan reconciler | 1-й проход через 30 с, далее каждые 8 ч | Отзыв осиротевших клиентов (`bot_orphaned_clients_revoked_total`) |
| Backup scheduler | ежедневно в 03:00, retention 30 | Бэкап БД + суточная обрезка audit_log (`AUDIT_LOG_RETENTION_DAYS`) |
| Heartbeat scheduler | `HEARTBEAT_INTERVAL` (по умолчанию 300 с) | POST `{}` в `HEARTBEAT_URL` |
| Trial cleanup scheduler | каждые 3 ч | Чистка истёкших trial-подписок |
| Subscription sync worker | каждые 5 мин (+ hourly reconcile платежей) | Обработка `subscription_nodes` в pending-статусах |
| Subscription expire worker | каждый час | Отключение истёкших подписок |
| Subscription reminder worker | каждые 30 мин | Напоминания об истечении (3д/1д/3ч) |
| Subscription traffic worker | каждые 60 мин | Проверка квот трафика, уведомления и восстановление доступа |

`NOTIFICATIONS_ENABLED` (по умолчанию `true`) управляет пользовательскими уведомлениями:
- `false` — reminder-воркер не стартует вовсе; traffic-воркер работает в режиме `RunRecovery` (восстанавливает доступ после сброса квоты панелью, но не шлёт сообщений пользователям); в лог пишется Warn.
- Полезно при локальном запуске против копии продовой БД, чтобы реальные пользователи не получали сообщения.



## 5. Troubleshooting

### 5.1 Bot won't start

**Symptom:** Process exits immediately, logs show "Failed to ..."

**Common causes:**

| Error | Cause | Fix |
|-------|-------|-----|
| `Failed to load config: TELEGRAM_BOT_TOKEN is required` | Missing env var | Set in `.env` or export |
| `Failed to initialize database` | Permission denied or disk full | Check `data/` dir, permissions |
| `Failed to connect to 3x-ui panel` | Wrong node host, panel down | Verify `nodes.host` in DB, then `curl <panel_host>` |
| `listen tcp :8880: bind: address already in use` | Port occupied | Change `WEB_SERVER_PORT` or kill process using port |

**Diagnostic:**
```bash
# Check config
cat .env | grep -v '^#'

# Test DB connection
sqlite3 ./data/rs8kvn.db "SELECT 1;"

# Test XUI panel
curl -H "Authorization: Bearer <api_token>" "<panel_host>/panel/api/server/status"

# Check port
lsof -i :8880
netstat -tlnp | grep 8880
```

---

### 5.2 Bot starts but doesn't respond to messages

**Symptom:** `/start` sends no reply.

**Check:**
1. **Bot token valid?** Verify with @BotFather
2. **Webhook configured?** Bot uses `GetUpdates`, so webhook must be deleted:
   ```bash
   curl "https://api.telegram.org/bot$TOKEN/deleteWebhook"
   ```
3. **Bot is running?** `docker ps`, `ps aux | grep rs8kvn_bot`
4. **Updates received?** Check logs: `logger.Info("Received update")`
5. **Rate limited?** Check `ratelimiter` metrics (not exposed yet)

**Fix:**
```bash
# Reset webhook
curl "https://api.telegram.org/bot$TELEGRAM_BOT_TOKEN/deleteWebhook"

# Restart bot
docker restart rs8kvn_bot
```

---

### 5.3 Subscription creation fails

**Symptom:** User clicks "Get subscription" → error message.

**Common errors:**

| Error | Cause | Fix |
|-------|-------|-----|
| `failed to create client` | 3x-ui unreachable | Check `nodes.host` and `nodes.api_token` in DB |
| `context deadline exceeded` | XUI slow response | Increase timeout in `config` |
| `cannot allocate UUID` | DB full or read-only | Check disk space, DB permissions |

**Debug steps:**
```bash
# Check XUI directly
curl -H "Authorization: Bearer <api_token>" "<panel_host>/panel/api/inbounds/list"

# Check DB state
sqlite3 ./data/rs8kvn.db "SELECT * FROM subscriptions WHERE telegram_id = <user_id> ORDER BY created_at DESC LIMIT 5;"

# Watch logs while testing
docker logs -f rs8kvn_bot 2>&1 | grep -E "error|failed|subscription"
```

> **Note:** Node configuration is managed via the `nodes` table in the database. Check node state:
```sql
SELECT id, name, type, is_active, host, subscription_url FROM nodes;
SELECT sn.* FROM subscription_nodes sn WHERE sn.subscription_id = (SELECT id FROM subscriptions WHERE subscription_id = 'subID');
```

---

### 5.4 Trial page returns 500

**Symptom:** `/i/INVITECODE` shows "Internal Server Error".

**Check:**
1. **Invite code valid?** Query DB:
   ```sql
   SELECT * FROM invites WHERE code = 'INVITECODE';
   ```
2. **IP rate limited?** Check `trial_requests` table:
   ```sql
   SELECT COUNT(*) FROM trial_requests WHERE ip = 'user_ip' AND created_at > datetime('now','-1 hour');
   ```
3. **XUI reachable?** (same as above)
4. **File permission:** `data/` writable for creating trial clients

**Logs to check:**
```bash
grep "trial" ./data/bot.log | tail -50
```

---

### 5.5 `/sub/{subID}` returns 502/empty

**Symptom:** Subscription link doesn't work.

**Possible causes:**
- XUI panel down
- `subID` invalid/expired
- Cache corrupted
- The upstream node answers 404 for that subID (the subscription exists but nothing converts, so the endpoint returns 404 `Subscription not found`)

**Check what the body actually is:**
```bash
curl -fsS http://127.0.0.1:8880/sub/<subID> -o sub.json
jq 'length' sub.json          # number of profiles (one per node)
jq -c '.[0]' sub.json > one.json
xray -test -config one.json   # `xray -test` takes ONE object, not the array
```
A `404 Subscription not found` in the response means either the subscription row is
inactive/expired or every upstream source failed to produce a convertible config —
check the source fetch errors first:
```bash
grep "Failed to fetch from node" ./data/bot.log | tail -5
```

**Fix:**
```bash
# Check subID in DB
sqlite3 ./data/rs8kvn.db "SELECT subscription_id, status, expires_at FROM subscriptions WHERE subscription_id = 'abc123';"

# Invalidate cache (restart bot)
docker restart rs8kvn_bot

# Check proxy logs
docker logs rs8kvn_bot | grep "subserver"
```

**Check node state:**
```sql
-- Check subscription and its nodes
SELECT s.subscription_id, s.status, n.name, n.type, n.subscription_url, n.is_active
FROM subscriptions s
JOIN subscription_nodes sn ON sn.subscription_id = s.id
JOIN nodes n ON n.id = sn.node_id
WHERE s.subscription_id = 'your-sub-id';

-- Check sync state
SELECT subscription_id, node_id, status, retry_count, last_error
FROM subscription_nodes
WHERE subscription_id = (SELECT id FROM subscriptions WHERE subscription_id = 'your-sub-id');
```

---

### 5.6 High memory usage

**Symptom:** Container/binary uses >200MB RAM.

**Common causes:**
- Large broadcast in progress
- Cache size too large (default 1000, could increase)
- Memory leak (goroutine leak)

**Diagnose:**
```bash
# Docker stats
docker stats rs8kvn_bot

# Count goroutines — pprof endpoint в коде НЕ включён (нет ни net/http/pprof,
# ни обработчика SIGUSR1; сигналы: SIGINT/SIGTERM/SIGQUIT, cmd/bot/main.go).
# Горутины/heap профили доступны только через go test/локальный запуск с pprof-обвязкой.
```

**Mitigation:**
- Increase `GOGC` (default 100, lower = more frequent GC; в compose уже заданы `GOMEMLIMIT=67108864` и `GOGC=40`)
- Reduce `CacheMaxSize` (recompile)
- Restart bot (graceful shutdown respects in-flight handlers)

---

### 5.7 Database locked / slow queries

**Symptom:** Logs show "database is locked" or timeouts.

**Cause:** SQLite allows only 1 writer. Concurrent writes queue.

**Solutions:**
1. **Пул соединений**: `MaxOpenConns=4`, `MaxIdleConnsDB=4`; SQLite использует WAL с busy timeout 5s. Не увеличивайте пул вслепую: SQLite допускает одного writer, а больше соединений не ускоряет конкурентные записи.
2. **Сначала измерить**: `db_pool_waits_total` и `db_pool_wait_seconds_total` — накопленные значения ожидания с начала процесса, не размер очереди. Сравнивайте прирост между scrape/рестартами и сопоставляйте с DB latency и логами `database is locked`.
3. **Снизить конкурирующие записи** только по подтверждённой причине; trial cleanup каждые 3 часа, backup ежедневно.
4. Рассматривать PostgreSQL при доказанной write contention/нагрузке, а не по одному высокому cumulative wait count.

**Check locking:**
```bash
sqlite3 ./data/rs8kvn.db "PRAGMA wal_checkpoint(TRUNCATE);"
sqlite3 ./data/rs8kvn.db "PRAGMA journal_mode=WAL;"
```

---

### 5.8 XUI API errors (retry with backoff)

**Symptom:** XUI API calls failing with transient errors.

**Log:** `"XUI API error"`, `"retrying after backoff"`, or similar.

**Note:** The system uses `RetryWithBackoff` with exponential backoff + jitter (up to 3 total attempts (2 retries)).

**Fix:**
1. Check 3x-ui panel is up: `curl -H "Authorization: Bearer <api_token>" "<panel_host>/panel/api/server/status"`
2. Verify `nodes.host` and `nodes.api_token` in database are correct
3. Check panel logs for errors
4. Retries happen automatically — check logs after ~30s for recovery
5. DNS errors will fast-fail without retries

**For persistent issues:** Restart bot to clear any cached state.

---

### 5.9 Logs fill disk

**Symptom:** `data/bot.log` grows beyond 10MB or rotated files are not being created.

**Cause:** Rotation misconfigured or log level `debug` with high traffic.

**Fix:**
```bash
# Truncate log (safe, lumberjack will continue)
> ./data/bot.log

# Adjust rotation in logger config (code: internal/logger/logger.go)
# MaxSize: 10 MB, MaxBackups: 2, MaxAge: 14 days
```

**Logrotate alternative:** See section 4.4.

---

### 5.10 Subscription sync stuck in pending state

**Symptom:** Subscription nodes remain in `pending_add`, `pending_remove`, or `pending_update` status.

**Check:**
```sql
-- Find stuck subscription nodes
SELECT subscription_id, node_id, status, retry_count, retry_at, last_error, updated_at
FROM subscription_nodes
WHERE status LIKE 'pending_%'
ORDER BY updated_at DESC;
```

**Common causes:**
- VPN node unreachable (check node host and API token in `nodes` table)
- XUI panel rejecting client creation (inbound ID mismatch)
- Network timeout to VPN node

**Fix:**
1. Check node connectivity: verify `nodes` table has correct host/api_token
2. Review `last_error` column for specific error messages
3. The background `SyncPendingNodes` worker retries with exponential backoff automatically
4. For persistent stuck states, restart bot to reset worker state
5. Check `bot_orphaned_clients_revoked_total` for orphan reconciliation activity

---

## 6. Scaling

### 6.1 Current Limitations

| Resource | Limit | Notes |
|----------|-------|-------|
| DB writes | ~1/sec | SQLite single-writer |
| Concurrent handlers | 10 | Config `MaxConcurrentHandlers` |
| Cache size | 1000 subs | `CacheMaxSize` constant |
| Users | ~10k comfortably | Memory: ~100 bytes/user |

### 6.2 When to Scale

- **>10k active users:** Consider PostgreSQL
- **>50k users:** Consider read replica, sharding by inbound
- **High write load:** Multiple XUI panels (shard by user ID hash)

### 6.3 Horizontal Scaling (multiple bot instances)

**Not supported for polling mode** — Telegram only allows one `getUpdates` connection per bot token.

**To scale horizontally:**
1. Switch to **webhook mode** (requires public HTTPS URL)
2. Put multiple bot instances behind load balancer
3. Share same database (PostgreSQL required)
4. Use Redis for distributed cache (instead of in-memory)

**Complexity:** High. Not recommended for <100k users.

### 6.4 Vertical Scaling

**Increase resources:**
- **Memory:** 128MB → 512MB (if cache increased)
- **CPU:** 0.5 cores → 1-2 cores (if high traffic)
- **Disk:** SSD recommended for SQLite performance

**Docker:**
```yaml
deploy:
  resources:
    limits:
      memory: 512M
      cpus: "1.0"
```

---

## 7. Security Hardening

### 7.1 Checklist

- [ ] Use HTTPS for node panel URLs (`nodes.host`, no HTTP in production)
- [ ] Set strong `TELEGRAM_BOT_TOKEN` (20+ chars, random)
- [ ] Restrict `.env` permissions: `chmod 600 .env`
- [ ] Run Docker with `--read-only` (not possible due to SQLite writes)
- [ ] Enable `no-new-privileges:true` (already in docker-compose)
- [ ] Use non-root user (already in Dockerfile)
- [ ] Regular OS security updates
- [ ] Enable Sentry for error monitoring
- [ ] Configure firewall: only 8880 port open to internet (optional, health checks)
- [ ] Backup encryption (if using S3, enable SSE)
- [ ] Monitor `/healthz` with external service (UptimeRobot, healthchecks.io)
- [ ] Review logs daily for `error`/`warn` level

### 7.2 Secret Management

**Do NOT:**
- Commit `.env` to git (in `.gitignore`)
- Share secrets in logs
- Use default credentials or tokens

**Do:**
- Use secrets manager (HashiCorp Vault, AWS Secrets Manager)
- Rotate XUI API token every 90 days
- Rotate Telegram bot token if exposed

### 7.3 Network Security

**Recommended reverse proxy (nginx):**
```nginx
server {
    listen 443 ssl http2;
    server_name vpn.example.com;

    location /healthz {
        proxy_pass http://localhost:8880;
        allow 127.0.0.1;  # Only local
        deny all;          # Block external health check probes
    }

    location /readyz {
        proxy_pass http://localhost:8880;
        allow 127.0.0.1;
        deny all;
    }

    # /sub and /i endpoints can be public
    location /sub/ {
        proxy_pass http://localhost:8880;
        limit_req zone=sub burst=10 nodelay;
    }

    location /i/ {
        proxy_pass http://localhost:8880;
        limit_req zone=trial burst=5 nodelay;
    }
}
```

**Rate limiting nginx:**
```nginx
limit_req_zone $binary_remote_addr zone=trial:10m rate=3r/m;
limit_req_zone $binary_remote_addr zone=sub:10m rate=30r/m;
```

---

## 8. Telegram Stars

Telegram Stars — второй платёжный провайдер: счёт выставляет сам бот
(`pre_checkout_query` + `successful_payment`), без внешнего провайдера и без webhook.
Активный провайдер выбирается переменной `PAYMENT_PROVIDER` при `PAYMENT_ENABLED=true`;
Platega-flow при этом не переписывается. Stars-клиент (второй Telegram-инстанс)
поднимается только когда Stars реально нужен: активный провайдер
`telegram_stars` **или** уже существующие Stars-заказы в БД (для `/refund` по
старым заказам после переключения на Platega). В Platega-only деплойменте
второй инстанс не создаётся и Stars-код не исполняется.

### 8.1 Переменные окружения

| Переменная | Значение | Default | Назначение |
|------------|----------|---------|------------|
| `PAYMENT_ENABLED` | `true` / `false` | `false` | Включает продажи в боте |
| `PAYMENT_PROVIDER` | `platega` / `telegram_stars` | `platega` | Активный платёжный провайдер |
| `PLATEGA_CALLBACK_ENABLED` | `true` / `false` | `false` | Legacy HTTP-callback Platega (расчёт старых заказов без новых продаж) |
| `STARS_INVOICE_TTL` | Go-duration (`15m`, `30m`, `1h`) | `15m` | Локальный срок жизни Stars-invoice (`payment_expires_at`) |

Platega-креды (`PLATEGA_MERCHANT_ID`, `PLATEGA_SECRET`) обязательны, когда Platega в работе:
`PAYMENT_ENABLED=true` c `PAYMENT_PROVIDER=platega` либо `PLATEGA_CALLBACK_ENABLED=true`.
При `PAYMENT_PROVIDER=telegram_stars` без Platega-callback креды не требуются.

**Локальный TTL Stars-invoice.** `payment_expires_at` Stars-заказа = `STARS_INVOICE_TTL`
(по умолчанию **15 минут**); серверного TTL у Telegram-invoice нет, локальный expiry — UX-ограничение.
Истёкший pending гасится свипом (`reconcilePendingOrder`) примерно через TTL + 10 мин запаса.

**Потерянный `successful_payment` разбирается вручную.** Telegram повторяет доставку
`successful_payment` ограниченное время; автоматической сверки по `getStarTransactions`
у бота нет (она могла возвращать деньги за уже оказанную услугу после обрезки журнала).
Если покупатель сообщил об оплате, которой нет в БД, — по `/paysupport`: проверьте
`getStarTransactions` бота в Telegram/Bot API по charge ID, затем либо верните Stars
командой `/refund` (если заказ есть), либо `refundStarPayment` по charge ID, если заказ
не создался. Заказ, оставшийся `pending`, гасится свипом (`reconcilePendingOrder`)
примерно через TTL + 10 мин запаса; повторная доставка webhook'а после этого поднимает
его как обычную оплату.

### 8.2 Переключение на Stars (rollout-чеклист)

1. Развернуть код с `PAYMENT_PROVIDER=platega` — поведение продаж не меняется (обновление — по разделу 2). Stars-клиент поднимается и в этом режиме, пока в БД есть Stars-заказы: возвраты `/refund` по уже оплаченным Stars-заказам работают при любом активном провайдере.
2. **Закрыть/settle legacy pending Platega.** Если есть незавершённые Platega-заказы — дождаться их расчёта (оплата/возврат/отмена) при `PLATEGA_CALLBACK_ENABLED=true` и оставленных Platega-кредах. Не переключать провайдера, пока окно settlement не закрыто (шаг 8).
3. Создать **отдельные** XTR-товары (`currency='XTR'`, `price_cents` = цена в Stars) в состоянии **`is_active=false`**: до переключения провайдера Platega их не видит — активный XTR-товар не может быть продан через Platega. RUB-товары и их цены не трогать: цену товара после первого заказа менять запрещено.
4. **Переключить провайдера:** `PAYMENT_PROVIDER=telegram_stars`, `PAYMENT_ENABLED=true` и перезапустить бота.
5. **Активировать XTR-товары** (`is_active=true`) и проверить: `currency='XTR'`, `price_cents > 0`, лимиты Telegram соблюдены. После переключения деактивировать RUB-товары (`is_active=false`), если они ещё активны, — цены и строки RUB-товаров при этом не изменяются.
6. До приёма трафика проверить: `/paysupport` и `/terms` отвечают; на балансе Stars-бота достаточно средств для возвратов.
7. Smoke: buy → invoice → pre-checkout `OK=true` → оплата → продление + уведомление; повторный клик → «счёт уже отправлен»; `/refund <id>` → `canceled` + `payment_refunded`.
8. **Держать legacy callback доступным на окно settlement:** `PLATEGA_CALLBACK_ENABLED=true`, пока старые Platega-заказы рассчитываются (в т.ч. опоздавшие оплаты в течение TTL ссылок). После расчёта: `PLATEGA_CALLBACK_ENABLED=false`, Platega-креды ротируются по регламенту секретов (раздел 7.2).

### 8.3 Rollback

1. `PAYMENT_ENABLED=false` — продажи остановлены, новые Stars-invoice не создаются; legacy Platega-callback продолжает работать при `PLATEGA_CALLBACK_ENABLED=true`.
2. Уже оплаченные Stars-заказы не откатываются — возврат выполняется командой `/refund <order_id>` (раздел 8.5). Stars-заказы в БД есть, поэтому Stars-клиент поднимется и после возврата к Platega-продажам — возвраты остаются рабочими.
3. **Возврат к продажам через Platega — юридическое решение, а не технический дефолт:** цифровые товары и услуги внутри Telegram оплачиваются Stars (Bot Developer Terms 6.2). Технический rollback по умолчанию — остановка продаж с сохранением работающих возвратов.

### 8.4 Обязательные шаги до прода (compliance)

- `/paysupport` — обязательная команда (FAQ Telegram); текст `SupportText()` уже есть.
- `/terms` — доступ к соглашению; текст `TermsText()` уже есть, кнопка в меню тоже.
- Подтверждение условий — текст в карточке покупки («Оплачивая счёт, вы принимаете соглашение»). Персистентный флаг согласия не вводится: покупка сама является согласием (миграции БД не меняются).
- Споры и возвраты — владелец бота; процедура возврата описана в разделе 8.5 и исполняется командой `/refund`.
- На балансе Stars-бота держать запас на возвраты.

### 8.5 Возврат: `/refund <order_id>`

Команда admin-only, работает только с Stars-заказами (`payment_provider='telegram_stars'`).
Возврат только полный — сумма не указывается; `refundStarPayment` списывает средства с баланса Stars-бота,
поэтому запас на балансе должен покрывать возвраты.

**Семантика идемпотентности:**

| Ситуация | Результат |
|----------|-----------|
| Заказ уже в статусе `canceled` | No-op: админу явно сообщается «возврат уже выполнен ранее» (sentinel `ErrStarsOrderAlreadyRefunded`), Telegram не вызывается, покупатель не уведомляется повторно |
| Статус заказа не `paid` | Ошибка, состояние не меняется |
| `CHARGE_ALREADY_REFUNDED` (возврат в Telegram уже совершён) | Трактуется как **успех**: возврат в Telegram повторять не нужно, доводится только фиксация состояния в БД |
| Прочие ошибки Telegram (например, не хватило Stars на балансе бота) | Ошибка; **БД не трогается**, доступ сохраняется, администратору уходит уведомление о платёжной проблеме |
| Успешный возврат | `paid → canceled` + перевод на free-план (если нет других активных paid-заказов) + событие аудита `payment_refunded` в той же транзакции; после коммита — синхронизация подписки с узлами и уведомление пользователю и админу |

**Политика оставшегося оплаченного периода:** `/refund` не пересчитывает остаток
оплаченного периода по нескольким covering-заказам (CAS считает covering-заказы
оплаченными по их `expires_at`). Если по подписке есть другой оплаченный заказ,
доступ после downgrade сохраняется на его срок — это осознанная политика
«доступ сохраняется для ручной сверки», а не баг; спорные случаи разбираются
владельцем бота вручную.

Отдельно обрабатывается разрыв между Telegram и БД: если возврат в Telegram прошёл, а запись в БД
не применилась, администратор получает уведомление («деньги возвращены, состояние не применено») и
сверяет заказ по charge ID вручную. Именно поэтому `CHARGE_ALREADY_REFUNDED` считается успехом:
повторный `/refund` после такого разрыва не должен упираться в ошибку Telegram.

---

## 9. Support

**Issues:** https://github.com/kereal/rs8kvn_bot/issues  
**Security:** security@kereal.me (example — configure real email)

**Before reporting:**
1. Check logs in `data/bot.log`
2. Verify configuration (`.env`)
3. Test 3x-ui panel connectivity
4. Include version: `./rs8kvn_bot --version` or logs startup line

---

*This guide is maintained against the current codebase.*
