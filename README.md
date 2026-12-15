# Remote Docker Manager

Веб-интерфейс для управления Docker на удалённом сервере через SSH (курсовая работа).
Бэкенд — Go, фронтенд — React (Vite). Управление контейнерами, образами и томами, постоянный пул SSH-соединений, проброс портов (SSH-туннели), настроенный CORS.

## Возможности

- Подключение по SSH: пароль или приватный ключ (в т.ч. с парольной фразой). Учётные данные живут только в памяти сервера.
- **Пул соединений**: одно постоянное SSH-соединение на сеанс, keep-alive, автопереподключение при обрыве, закрытие по таймауту простоя, лимит соединений, корректное завершение.
- Проверка ключа сервера (TOFU): при первом подключении показывается отпечаток, при смене ключа подключение блокируется.
- Контейнеры: список, поиск/фильтр, start/stop/restart/pause, удаление, запуск нового, inspect, статистика, **живые логи (SSE)**.
- Образы: список, pull, удаление, prune. Тома: список (с указанием, кем используются), создание, удаление, prune.
- **Проброс портов** (аналог `ssh -L`): слушает только 127.0.0.1, счётчики трафика и соединений.
- Журнал действий сеанса.
- **CORS**: явный список разрешённых источников (`CORS_ORIGINS`), поддержка preflight и cookie (`Allow-Credentials`), `*` запрещена.

## Быстрый старт

Нужны Go 1.22+ и Node.js 18+.

# 1. Скачайте архив linux-amd64 с https://go.dev/dl/ (обычно он попадёт в ~/Downloads или ~/Загрузки)
cd ~/Downloads

# 2. Распакуйте в домашнюю папку
mkdir -p ~/.local

tar -C ~/.local -xzf go1.X.Y.linux-amd64.tar.gz

# 3. Добавьте Go в PATH
echo 'export PATH=$PATH:$HOME/.local/go/bin' >> ~/.bashrc

source ~/.bashrc

# 4. Проверьте
go version

```bash
# MongoDB для журнала + тестовый SSH-сервер с Docker (нужен установленный Docker)
docker compose up -d

# бэкенд
cd backend
go mod tidy          # создаст go.sum (зависимости: golang.org/x/crypto, go.mongodb.org/mongo-driver)
go test ./...
MONGO_URI=mongodb://127.0.0.1:27017 go run ./cmd/server   # без MONGO_URI журнал хранится в памяти
# MongoDB необязательна. Если порт 27017 занят: MONGO_PORT=27018 docker compose up -d и MONGO_URI=mongodb://127.0.0.1:27018

# фронтенд (в другом терминале)
cd frontend
npm install
npm run dev          # http://localhost:5173
```

Откройте http://localhost:5173 и подключитесь к серверу с установленным Docker.
Для отладки без своего сервера: `docker compose up -d`, затем хост `127.0.0.1`, порт `2222`, пользователь/пароль `tester`.

Пользователь на сервере должен иметь право выполнять `docker` (состоять в группе `docker`).

## Настройка (переменные окружения бэкенда)

См. `.env.example`.

| Переменная | По умолчанию | Описание |
|---|---|---|
| `LISTEN_ADDR` | `127.0.0.1:8080` | адрес API |
| `CORS_ORIGINS` | `http://localhost:5173,http://127.0.0.1:5173` | разрешённые источники через запятую |
| `COOKIE_SECURE` | `false` | `true` при работе по HTTPS |
| `COOKIE_SAMESITE` | `lax` | `lax`/`strict`/`none` (`none` требует `COOKIE_SECURE=true`) |
| `IDLE_TIMEOUT` | `30m` | закрывать соединение после простоя |
| `KEEPALIVE_INTERVAL` | `30s` | период keep-alive |
| `COMMAND_TIMEOUT` | `30s` | таймаут одной docker-команды |
| `DIAL_TIMEOUT` | `10s` | таймаут установки SSH-соединения |
| `MAX_CONNECTIONS` | `20` | максимум соединений в пуле |
| `LOGIN_RATE_PER_MIN` | `10` | лимит попыток входа с одного IP |
| `KNOWN_HOSTS_FILE` | `./data/known_hosts.json` | доверенные ключи серверов |
| `INSECURE_HOST_KEY` | `false` | **только для разработки**: не проверять ключ сервера |
| `MONGO_URI` | пусто | строка подключения к MongoDB для журнала (пусто — журнал только в памяти) |
| `MONGO_DB` | `dockerweb` | имя базы данных |
| `JOURNAL_TTL_DAYS` | `90` | через сколько дней MongoDB удаляет записи журнала (0 — никогда) |
| `DEPLOY_MAX_MB` | `50` | максимальный размер загружаемого проекта |
| `DEPLOY_TIMEOUT` | `15m` | лимит на одно развёртывание (включая сборку образа) |

Фронтенд: `VITE_API_URL` необязательна — по умолчанию API ищется на том же имени хоста, что и страница, порт 8080 (так cookie сеанса работает одинаково при `localhost` и `127.0.0.1`). Если фронтенд открывается с другого адреса, добавьте его в `CORS_ORIGINS`.

## API

Ошибки: `{"error":{"code","message","details"}}`. Сеанс — HttpOnly-cookie `dm_session`.

| Метод | Путь | Назначение |
|---|---|---|
| GET | `/api/health` | проверка работы |
| POST | `/api/connect`, `/api/disconnect` | открыть / закрыть сеанс |
| GET | `/api/session`, `/api/overview` | сеанс, сводка |
| GET | `/api/journal?page&perPage&q&action&status&from&to` | журнал с фильтрами и пагинацией (`status` = `ok`/`error`, `from`/`to` — время RFC3339) |
| GET, POST | `/api/containers` | список / запуск |
| GET, DELETE | `/api/containers/{id}` | inspect / удаление (`?force=true`) |
| POST | `/api/containers/{id}/{start\|stop\|restart\|pause\|unpause}` | действие |
| GET | `/api/containers/{id}/logs`, `/logs/stream` (SSE), `/stats` | логи, поток логов, статистика |
| GET, POST, DELETE | `/api/images`, `/api/images/pull`, `/api/images/prune` | образы |
| POST | `/api/deploy` | развёртывание проекта (multipart: `name`, `source`=`upload`/`git`, `file` или `gitUrl`+`gitBranch`, `ports`, `env`, `volumes`, `restart`, `replace`). Ответ — поток текста с ходом выполнения; последняя строка `::result {json}` или `::error текст` |
| GET | `/api/images/search?q=` | поиск образов в Docker Hub (`docker search` на сервере, нужен интернет на сервере) |
| GET, POST, DELETE | `/api/volumes`, `/api/volumes/{name}`, `/api/volumes/prune` | тома |
| GET, POST, DELETE | `/api/tunnels`, `/api/tunnels/{id}` | туннели |

## Безопасность

- Все значения из запросов проходят строгую валидацию и экранируются перед подстановкой в команду (защита от shell-инъекций).
- Запросы с изменением состояния принимаются только с разрешённого `Origin` (защита от CSRF), CORS без `*`.
- Пароли и ключи не логируются и не сохраняются; в браузере (localStorage) запоминаются только хост и имя пользователя.
- Сервер по умолчанию слушает только localhost. Для доступа по сети ставьте за HTTPS-прокси и включайте `COOKIE_SECURE`.

## Структура

```
backend/
  cmd/server          точка входа, graceful shutdown
  internal/sshpool    пул соединений, keep-alive, переподключение, туннели
  internal/docker     команды Docker через SSH и разбор вывода
  internal/api        HTTP-обработчики, CORS, rate limit, SSE
  internal/hostkeys   хранилище доверенных ключей
  internal/validate, shellquote, journal, config
frontend/             React-приложение (Vite)
docs/                 РАЗБОР_ПРОЕКТА.md — как всё устроено простыми словами
```

## Ограничения и что проверено

- Логи — через SSE (проще WebSocket и достаточно для однонаправленного потока).
- Журнал действий хранится в памяти (не в БД) и очищается с сеансом.
- Docker управляется через CLI на сервере по SSH, а не через Docker API.
- Модульные и API-тесты бэкенда (с подменой SSH-клиента) проходят с `-race`. Реальное SSH-подключение и сборка фронтенда в среде разработки не запускались (не было доступа к сети для `go mod download` / `npm install`) — при первом запуске выполните `go mod tidy` и `npm install` и проверьте работу на тестовом сервере (`docker compose`).

## Развёртывание проекта («Развернуть»)

Страница «Развёртывание»: выберите архив проекта (`.zip`, `.tar.gz`, `.tgz`, `.tar`) или одиночный `Dockerfile` / `docker-compose.yml` — либо укажите публичный https-адрес git-репозитория. Бэкенд по SSH:

1. создаёт чистую папку `~/dockerweb-deploy/<имя>` на сервере;
2. кладёт туда проект: загруженный архив проверяется и пересобирается в «чистый» tar (отклоняются пути с `..`, пропускаются ссылки и устройства, ограничен размер) и отправляется на сервер через stdin команды `tar -x` (аналог `scp`); для git на сервере выполняется `git clone --depth 1` (нужен `git`);
3. если есть `docker-compose.yml` — `docker compose -p <имя> up -d --build`, иначе по `Dockerfile` — `docker build -t <имя>:latest .`, удаление старого контейнера (если включено «Заменить») и `docker run -d` с портами, переменными и томами из формы;
4. весь вывод команд идёт в консоль на странице в реальном времени; результат записывается в журнал.

На сервере нужны: `tar`, Docker (для compose — Docker Compose v2), для git-источника — `git`. Приватные репозитории не поддерживаются (клонирование без запроса пароля).

## Журнал и MongoDB

Журнал действий хранится в коллекции `journal` MongoDB (если задан `MONGO_URI`), записи привязаны к серверу `user@host:port`, поэтому история остаётся после выхода и перезапуска бэкенда. Поиск по тексту, фильтры (действие, результат, даты) и постраничный вывод выполняются запросами к БД (индекс `server + time`, TTL-индекс по сроку хранения). Если `MONGO_URI` не задан — используется хранилище в памяти (последние 1000 записей на сервер).

