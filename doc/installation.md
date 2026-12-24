# Установка и настройка rs8kvn_bot

## Требования
- **Telegram-бот** — токен от @BotFather
- **Telegram ID администратора**
- **Публичный HTTPS-адрес** для ссылок подписок
- **Панель 3x-ui или другой VPN-источник** — если используете управляемую выдачу доступа; источник можно подключить после запуска приложения
- **Минимальные ресурсы:** 1 ядро CPU, 128 МБ RAM, 1 ГБ диска (до ~10 тыс. пользователей)

## Как получить Telegram ID администратора

Напишите сообщение боту [@userinfobot](https://t.me/userinfobot) — он пришлёт ваш ID.

## Настройка панели 3x-ui (если используется)

1. Создайте inbound **VLESS+Reality+Vision** в панели 3x-ui
2. Запомните **inbound ID** (виден в списке inbounds, обычно `1`)
3. Убедитесь, что API панели доступен с хоста бота:
   ```bash
   curl -H "Authorization: Bearer <api_token>" http://your-panel-ip:2053/panel/api/server/status
   ```
   В ответе должен прийти JSON с `success: true`. `<api_token>` — токен API панели, созданный в настройках безопасности 3x-ui; в production он хранится в таблице `nodes` (`nodes.api_token`).

### Установка

### Вариант 1: Docker с GitHub Container Registry (рекомендуется)

#### 1. Создайте структуру каталогов

```bash
mkdir -p rs8kvn_bot
cd rs8kvn_bot
```

#### 2. Настройте окружение

```bash
cp .env.example .env
# Отредактируйте .env своими значениями — см. таблицу конфигурации ниже
nano .env  # или другой редактор
```

**Важно:** задайте как минимум:
```env
TELEGRAM_BOT_TOKEN=your_bot_token_here
TELEGRAM_ADMIN_ID=123456789
GLOBAL_SUB_URL=https://vpn.example.com/sub/
```

Настройки VPN-источников (адрес панели, API-токен, inbound ID) хранятся в таблице `nodes` и добавляются после запуска приложения — см. ниже раздел [Добавление нод через SQL](#добавление-нод-через-sql).

#### 3. Создайте каталог данных

```bash
mkdir -p data
chmod 755 data
```

#### 4. Запустите в Docker

```bash
# Загрузите образ из GitHub Container Registry
docker pull ghcr.io/kereal/rs8kvn_bot:latest

# Запустите контейнер
docker run -d \
  --name rs8kvn_bot \
  --restart unless-stopped \
  --security-opt no-new-privileges:true \
  -v $(pwd)/.env:/app/.env:ro \
  -v $(pwd)/data:/app/data \
  -p 127.0.0.1:8880:8880 \
  ghcr.io/kereal/rs8kvn_bot:latest
```

#### 5. Посмотрите логи

```bash
docker logs -f rs8kvn_bot
```

Ищите строку: `Bot started successfully`

#### 6. Проверьте бота

Откройте Telegram и запустите бота: `/start`

#### 7. Остановка и запуск

```bash
docker stop rs8kvn_bot
docker start rs8kvn_bot
```

### Вариант 2: Docker Compose (полный пример)

Создайте `docker-compose.yml`:

```yaml
version: '3.8'

services:
  rs8kvn_bot:
    image: ghcr.io/kereal/rs8kvn_bot:latest
    container_name: rs8kvn_bot
    restart: unless-stopped

    # Security: Run as non-root user (matches UID/GID in Dockerfile)
    user: "1000:1000"

    volumes:
      # Read-only config file
      - ./.env:/app/.env:ro
      # Persistent data directory (must be writable)
      - ./data:/app/data

    environment:
      - TZ=Europe/Moscow
      # Go runtime memory optimization (optional, already set in Dockerfile)
      - GOMEMLIMIT=67108864
      - GOGC=40

    # Expose health check port for monitoring (optional)
    ports:
      - "127.0.0.1:8880:8880"

    # Security hardening
    security_opt:
      - no-new-privileges:true

    # Health check - verify application is ready
    healthcheck:
      test: ["CMD-SHELL", "wget -q -O - http://127.0.0.1:8880/healthz > /dev/null"]
      interval: 30s
      timeout: 10s
      retries: 3
      start_period: 30s

    # Resource limits for production
    deploy:
      resources:
        limits:
          cpus: "0.5"
          memory: 128M
        reservations:
          cpus: "0.1"
          memory: 32M

    # Logging
    logging:
      driver: "json-file"
      options:
        max-size: "10m"
        max-file: "3"

    # Graceful shutdown
    stop_grace_period: 90s
    stop_signal: SIGTERM
```

Запуск:
```bash
docker-compose up -d
docker-compose logs -f
```

### Вариант 3: Сборка из исходников

```bash
git clone https://github.com/kereal/rs8kvn_bot.git
cd rs8kvn_bot

go mod download

# Скопируйте и настройте окружение
cp .env.example .env
nano .env  # задайте нужные переменные

# Сборка
go build -ldflags="-s -w -X main.version=$(git describe --tags --abbrev=0 2>/dev/null || echo dev) -X main.commit=$(git rev-parse --short HEAD) -X main.buildTime=$(date -u +'%Y-%m-%dT%H:%M:%SZ')" -o rs8kvn_bot ./cmd/bot

# Запуск
./rs8kvn_bot
```

**Или запуск без сборки:**
```bash
go run ./cmd/bot
```

### Вариант 4: Разработка с Air (горячая перезагрузка)

```bash
go install github.com/air-verse/air@latest
air
```

Air автоматически пересобирает и перезапускает бота при сохранении Go-файлов.

---

## Конфигурация

### Полная таблица конфигурации

| Переменная | Описание | По умолчанию | Обязательна | Примечания |
|----------|-------------|---------|----------|-------|
| **Telegram** |
| `TELEGRAM_BOT_TOKEN` | Токен бота от @BotFather | — | ✅ | Формат: `123456:ABC-def...` |
| `TELEGRAM_ADMIN_ID` | Telegram ID администратора для уведомлений | `0` | ✅ | Должен быть положительным; взять у @userinfobot |
| `CONTACT_USERNAME` | Telegram-юзернейм поддержки | *(пусто)* | ❌ | Без `@` |
| **Сервер подписок** |
| `GLOBAL_SUB_URL` | Базовый URL ссылок подписок | — | ✅ | Строится как `GLOBAL_SUB_URL + <sub_id>` (например `https://vpn.example.com/sub/abc123`); корректный http/https URL, в production — HTTPS |
| `SUBSERVER_ACCESS_LOG` | Путь к логу доступа `/sub/{id}` | *(пусто)* | ❌ | Пусто — лог отключён; строка через пробел, значения в кавычках; при невозможности открыть файл запуск продолжается |
| **База данных** |
| `DATABASE_PATH` | Путь к файлу базы SQLite | `./data/rs8kvn.db` | ❌ | Каталог должен существовать |
| **Логирование** |
| `LOG_FILE_PATH` | Путь к файлу логов | `./data/bot.log` | ❌ | Ротация автоматически |
| `LOG_LEVEL` | Уровень логирования | `info` | ❌ | `debug`, `info`, `warn`, `error` |
| **Мониторинг** |
| `HEARTBEAT_URL` | URL для heartbeat POST (опционально) | — | ❌ | Каждые 5 минут отправляется `{}`; если задан — корректный http/https URL |
| `HEARTBEAT_INTERVAL` | Интервал heartbeat (секунды) | `300` | ❌ | Минимум 10 с |
| `SENTRY_DSN` | Sentry DSN для сбора ошибок | — | ❌ | https://sentry.io/...; если задан — корректный http/https URL |
| `WEB_SERVER_PORT` | Порт HTTP (web) сервера | `8880` | ❌ | 1–65535 |
| `METRICS_TOKEN` | Bearer-токен для `/metrics` | *(пусто)* | ❌ | Пусто = эндпоинт открыт; при публичном порту токен обязателен — метрики раскрывают имена нод и объёмы |
| **Админ-панель** |
| `ADMIN_LISTEN` | Адрес прослушивания админ-панели | `127.0.0.1:8881` | ❌ | Обязателен host (не пустой) и порт 1–65535; порт должен отличаться от `WEB_SERVER_PORT`; не-loopback бинд логируется WARN (`admin/server.go`) |
| `ADMIN_TOKEN` | Bearer-токен админ-панели | *(пусто)* | ❌ | Пусто = панель не стартует; отдалённый доступ — только SSH-туннель |
| `AUDIT_LOG_RETENTION_DAYS` | Срок хранения журнала аудита (дни) | `180` | ❌ | 0 = значение по умолчанию; допустимо 0–3650; обрезка пачками по 1000 после ежедневного бэкапа |
| **Триалы и рефералы** |
| `SITE_URL` | Базовый URL лендингов | `https://vpn.site` | ❌ | Корректный http/https URL; используется в Telegram-ссылках |
| `TRIAL_DURATION_HOURS` | Длительность триал-подписки | `3` | ❌ | 1–168 часов (максимум 7 дней) |
| `TRIAL_RATE_LIMIT` | Максимум trial-запросов с одного IP в час | `3` | ❌ | 1–100 |
| **Оплата** | | | | |
| `PAYMENT_ENABLED` | Включает платёжные кнопки в боте (Platega или Telegram Stars) | `false` | ❌ | При использовании Platega нужны её merchant ID и секрет |
| `PAYMENT_PROVIDER` | Активный платёжный провайдер | `platega` | ❌ | `platega` или `telegram_stars`; проверяется только при `PAYMENT_ENABLED=true` |
| `PLATEGA_MERCHANT_ID` | Merchant ID Platega | *(пусто)* | Обязательна при использовании Platega | Передаётся как `X-MerchantId`; обязательна при `PAYMENT_ENABLED=true` с `PAYMENT_PROVIDER=platega` либо `PLATEGA_CALLBACK_ENABLED=true` |
| `PLATEGA_SECRET` | Секрет webhook/API Platega | *(пусто)* | Обязательна при использовании Platega | Передаётся как `X-Secret`; держите в секрете; условия те же, что у `PLATEGA_MERCHANT_ID` |
| `PLATEGA_CALLBACK_ENABLED` | Оставить legacy HTTP-callback Platega включённым | `false` | ❌ | Досчитывает старые заказы Platega после перехода на `telegram_stars`, без новых продаж через Platega; нужны креды Platega |
| `STARS_INVOICE_TTL` | Локальный срок жизни счёта Telegram Stars (Go duration) | `15m` | ❌ | Например `15m`, `30m`, `1h`; должна быть положительной |
| **Уведомления пользователя** |
| `NOTIFICATIONS_ENABLED` | Запускает воркеры напоминаний об окончании и уведомлений о трафике | `true` | ❌ | Поставьте `false` для локального запуска на копии продовой базы, чтобы реальным пользователям не уходили сообщения |
| **Донаты** |
| `DONATE_CARD_NUMBER` | Карта для донатов (Т-Банк) | *(пусто)* | ❌ | Показывается в меню донатов |
| `DONATE_URL` | Ссылка на сбор донатов | *(пусто)* | ❌ | Т-Банк или другая |
| `DONATE_ENABLED` | Показывать кнопку «☕ Донат» в главном меню | `true` | ❌ | `true` / `false`; при false кнопка «💎 Premium» поднимается сразу под «📋 Подписка» |


### Настройки бесплатных подписок для 3x-ui v3.7.0

Для бесплатных клиентов бот отправляет и сохраняет следующие поля панели:

```json
{"reset":30,"resetDay":0,"resetMax":0,"trafficReset":"monthly","trafficResetDay":1}
```

Продление остаётся циклическим каждые 30 дней (`resetDay=0`), количество продлений не ограничено (`resetMax=0`), трафик сбрасывается первого числа каждого месяца. Триалам отправляется `reset=0`, они не продлеваются. Эти поля бот выставляет при переходе на любой тариф с лимитом трафика (и на `free`, и на платный) — профиль предыдущего тарифа или ручная правка в панели не сохраняются. Для безлимитного плана профиль не задаётся (`reset=0`/`never`) и панельная expiry не выставляется. Существующих клиентов пересоздавать не нужно: при следующей синхронизации бот обновляет настройки клиента сам (create на панели v3.13 дополняется update, а счётчик трафика сбрасывается best-effort). В боте также есть фолбэк, который при синхронизации восстанавливает истёкший срок бесплатного клиента.

### Добавление нод через SQL

Нодами управляют через таблицу `nodes`. Чтобы добавить ноду, вставьте строку и свяжите её с планом:

```sql
-- Добавьте ноду 3x-ui
INSERT INTO nodes (name, is_active, host, api_token, inbound_ids, subscription_url, type)
VALUES ('main', 1, 'http://panel:2053', 'your-token', '[1]', 'http://panel:2053/sub/', '3x-ui');

-- Добавьте ноду proxman
INSERT INTO nodes (name, is_active, host, api_token, inbound_ids, subscription_url, type)
VALUES ('proxman1', 1, 'http://proxman:8080', 'your-token', '[]', 'http://proxman:8080/sub/', 'proxman');

-- Добавьте fetch-ноду (read-only HTTP-источник, API-токен не нужен)
INSERT INTO nodes (name, is_active, host, api_token, inbound_ids, subscription_url, type)
VALUES ('external', 1, '', '', '[]', 'https://external-source.com/raw-proxy', 'fetch');

-- Свяжите ноду с планом (подставьте свои ID)
INSERT INTO plan_nodes (plan_id, node_id) VALUES (1, <node_id>);
```

**Типы нод:**
|Тип|Host|API-токен|Subscription URL|Описание|
|---|---|---|---|---|
|`3x-ui`|обязателен|обязателен|`http://panel/sub/`|Полный CRUD через API 3x-ui|
|`proxman`|обязателен|обязателен|`http://proxman/sub/`|Создание/удаление через webhook|
|`fetch`|пусто|пусто|`https://source/raw`|Read-only HTTP-источник, URL используется как есть|

### Замечания по безопасности

- **`GLOBAL_SUB_URL`** в production должен использовать **HTTPS** — ссылки подписок раздаются пользователям и не должны уходить по открытому HTTP. URL проверяется на корректность схемы `http`/`https`.
- Файлу `.env` нужны права `600` (чтение только владельцем)
- Никогда не коммитьте `.env` в репозиторий

---

## После установки

### 1. Проверьте установку

```bash
# Проверка состояния
curl http://localhost:8880/healthz

# Ожидается: JSON со status "ok" и объектом components.database со status "ok"

# Логи бота
docker logs rs8kvn_bot | tail -20
```

### 2. Проверьте выдачу подписки

1. Откройте Telegram
2. Запустите бота: `/start`
3. Нажмите «📥 Получить подписку»
4. Должны прийти ссылка подписки и QR-код

### 3. Команды администратора

Укажите ваш Telegram ID в `TELEGRAM_ADMIN_ID` в `.env`.

Команды, доступные только администратору:
- `/lastreg` — последние 10 подписчиков
- `/del <id>` — удалить подписку по ID из базы
- `/setplan <subscription_id> <plan_id> [days]` — сменить план подписки (с синхронизацией VPN-нод; если `days` не указан, сохраняется будущая дата окончания либо применяются стандартные 30 дней)
- `/send <id|@username> <msg>` — личное сообщение (лимит: 1 в минуту на админа)
- `/refstats` — статистика рефералов
- `/v` — версия бота

Рассылками управляют в веб-панели администратора (`/admin/`, см. `doc/broadcast.md`), а не командами в Telegram.

---

## Обновление с предыдущих версий

### С v2.x → v2.3.0

1. Сделайте резервную копию базы: `cp data/rs8kvn.db data/rs8kvn.db.backup`
2. Загрузите новый образ или пересоберите из исходников — встроенные миграции применяются автоматически
3. Обновите `.env`:
   - **Новая обязательная:** `GLOBAL_SUB_URL` (базовый URL ссылок подписок)
   - **Новая опциональная:** `SUBSERVER_ACCESS_LOG` (лог доступа к подпискам)
   - **Удалены:** `SUB_EXTRA_SERVERS_ENABLED`, `SUB_EXTRA_SERVERS_FILE` (больше не используются)
4. Перезапустите бота. Настройки нод живут в таблице `nodes` — добавляйте ноды через SQL (см. [Добавление нод через SQL](#добавление-нод-через-sql)).

**Несовместимые изменения:**
- `GLOBAL_SUB_URL` теперь **обязательна**. Без неё бот не стартует.
- Функция файла конфигурации дополнительных серверов (`SUB_EXTRA_SERVERS_FILE`) удалена.

### С v1.x → v2.x

1. Сделайте резервную копию базы: `cp data/rs8kvn.db data/rs8kvn.db.backup`
2. Загрузите новый образ — миграции применяются автоматически
3. Обновите `.env`:
   - Новая опциональная: `TRIAL_DURATION_HOURS`
4. Перезапустите бота

---

## Удаление

```bash
# Остановите и удалите контейнер
docker stop rs8kvn_bot && docker rm rs8kvn_bot

# Удалите образ
docker rmi ghcr.io/kereal/rs8kvn_bot:latest

# Удалите данные (⚠️  ЭТО УДАЛИТ ВСЕ ПОДПИСКИ)
rm -rf ./data

# Удалите .env
rm .env
```

---

## Поддержка

**Issues:** https://github.com/kereal/rs8kvn_bot/issues  
**Документация:** `doc/architecture.md`, `doc/operations.md`

**Перед обращением:**
1. Посмотрите логи: `docker logs rs8kvn_bot`
2. Проверьте настройки `.env` (особенно `GLOBAL_SUB_URL`)
3. Проверьте доступность 3x-ui: `curl -H "Authorization: Bearer <api_token>" http://your-panel-ip:2053/panel/api/server/status`
4. Приложите версию бота из стартовых логов

---

*Подробности архитектуры — в [architecture.md](architecture.md).*
