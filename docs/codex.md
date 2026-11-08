# Codex: Streamable HTTP со статическим Bearer-токеном

Режим для локального Codex или подключения к своему VPS. Сервис запускается отдельно;
Codex подключается к `/mcp` по HTTP и передаёт заранее настроенный секрет. OAuth-провайдер,
JWT, регистрация OAuth-клиента и `codex mcp login` не нужны.

## 1. Настройте сервер

Из корня репозитория скопируйте `.env.example` в `.env`, если файла ещё нет.
Заполните `TELEGRAM_BOT_TOKEN`, числовой `TELEGRAM_CHANNEL_ID` и отдельный `MCP_BEARER_TOKEN`.
Боту нужны права администратора канала на публикацию. Для первой проверки используйте
тестовый канал; секреты вводите в локальном редакторе, не в чате.

```dotenv
AUTH_MODE=bearer
MCP_BEARER_TOKEN=<отдельный случайный секрет>
PUBLIC_BASE_URL=http://127.0.0.1:8000
```

Сгенерировать 32 случайных байта как 64 hex-символа можно в **своём терминале**:

```powershell
# PowerShell 7; результат секретный, сохраните его в MCP_BEARER_TOKEN.
[Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
```

На Linux: `openssl rand -hex 32`. Не используйте токен бота в качестве MCP-ключа.
Конфигурация принимает токен длиной 32–512 ASCII-символов в формате Bearer token;
пробелы/переводы строк недопустимы. Проверка длины не заменяет случайную генерацию.
`OAUTH_*` в режиме `bearer` не нужны. Отсутствующий `AUTH_MODE` означает старый `oauth`,
а не автоматическое включение статического ключа.

## 2. Запустите сервис

Для локального доступа только через loopback запустите Docker Desktop/Engine и:

```powershell
docker compose up -d --build bridge
docker compose ps
Invoke-RestMethod http://127.0.0.1:8000/healthz
```

Health должен вернуть `{"status":"ok"}`. Без токена `/mcp` возвращает 401;
`WWW-Authenticate: Bearer realm="mcp-telegram"`. OAuth discovery в этом режиме отсутствует
(404) — это ожидаемо. Health не проверяет доступ к Telegram.

Если меняете `APP_PORT`, используйте этот порт и в локальном `PUBLIC_BASE_URL`, и в Codex.
Например, `APP_PORT=18000`, `PUBLIC_BASE_URL=http://127.0.0.1:18000`.
При запуске бинарника напрямую порт фиксирован на 8000 и слушает все интерфейсы;
`PUBLIC_BASE_URL` не является настройкой bind-адреса.

Для VPS установите `PUBLIC_BASE_URL=https://mcp.example.com`, `MCP_DOMAIN=mcp.example.com`,
настройте DNS и выполните `docker compose --profile https up -d --build`.
Внешний доступ должен идти через HTTPS reverse proxy, сохраняющий Host и Authorization.
Порт 8000 не открывайте в интернет. Инструкция: [deploy.md](deploy.md).

## 3. Передайте ключ клиенту Codex

Codex должен получить **тот же** секрет из своего окружения. `.env` сервера автоматически
не становится окружением Codex. Имя клиентской переменной в примерах —
`TELEGRAM_MCP_ACCESS_TOKEN`; её значение равно серверному `MCP_BEARER_TOKEN`.

В PowerShell 7 можно ввести его без отображения и сохранить для текущего пользователя:

```powershell
$mcpSecret = Read-Host 'MCP Bearer token' -AsSecureString
$mcpPlain = [System.Net.NetworkCredential]::new('', $mcpSecret).Password
[Environment]::SetEnvironmentVariable('TELEGRAM_MCP_ACCESS_TOKEN', $mcpPlain, 'User')
$env:TELEGRAM_MCP_ACCESS_TOKEN = $mcpPlain
Remove-Variable mcpPlain, mcpSecret
```

Это переменная окружения пользователя, не защищённое хранилище секретов: доступ к
учётной записи и `.env` следует ограничить. Для desktop-клиента полностью закройте
и запустите приложение заново, чтобы оно получило новое окружение. Для CLI запускайте
`codex` из терминала, в котором переменная уже задана. На сервере с клиентом под другой
учётной записью задайте переменную именно тому процессу/пользователю.

## 4. Добавьте MCP в Codex

Добавьте секцию к существующему `~/.codex/config.toml`, не заменяя остальные настройки.
На Windows обычно это `C:\Users\aleks\.codex\config.toml`.

```toml
[mcp_servers.telegram]
url = "http://127.0.0.1:8000/mcp"
bearer_token_env_var = "TELEGRAM_MCP_ACCESS_TOKEN"
tool_timeout_sec = 180
```

Для VPS замените URL на `https://mcp.example.com/mcp`. В `bearer_token_env_var` указывается
**имя переменной**, а не сам токен. На одном endpoint используется один настроенный канал.

Если Codex CLI установлен и доступен в PATH, альтернативный способ регистрации:

```powershell
codex mcp add telegram --url http://127.0.0.1:8000/mcp --bearer-token-env-var TELEGRAM_MCP_ACCESS_TOKEN
codex mcp list
```

Используйте один способ регистрации. Не запускайте `codex mcp login telegram`: это команда
OAuth, статический ключ уже настроен. После изменения конфигурации перезапустите клиент;
в CLI `/mcp` показывает подключённые серверы.
[Документация Codex](https://learn.chatgpt.com/docs/extend/mcp).

## 5. Проверьте подключение

1. Убедитесь, что видны `publish_digest` и `get_publication_status`.
2. Вызовите `get_publication_status` с `publication_id=codex-connection-check`.
   Для ещё не опубликованного ID ожидается `publication_not_found`. Это ошибка инструмента,
   которая подтверждает прохождение транспорта и авторизации; сообщений она не отправляет.
3. По отдельному запросу на публикацию отправьте короткий текст в тестовый канал. Пример
   аргументов ниже; дата — дата тестового выпуска, а не настройка расписания.

```json
{
  "publication_id": "codex:test:2026-11-08:1",
  "publication_date": "2026-11-08",
  "text": "Проверка Codex → MCP → Telegram."
}
```

4. Проверьте статус `published`, `message_id` и сообщение в канале.
5. Повторите те же аргументы: второго сообщения быть не должно. Не меняйте ID для обхода
   `partial`/`unknown`; используйте [процедуру восстановления](recovery.md).

## Ротация и ограничения

- Ключ общий для обоих инструментов. Отдельных пользователей, scopes, refresh или срока
  действия в этом режиме нет. Нужен новый секрет — замените `MCP_BEARER_TOKEN` в `.env`.
- Примените изменение: `docker compose up -d --force-recreate bridge`. При native-запуске
  остановите и запустите процесс. Обычный `docker compose restart` не перечитывает `env_file`.
- Обновите переменную клиента и перезапустите Codex. Старый ключ больше не принимается.
  Уже принятая публикация могла быть доставлена; проверьте её статус, не отправляйте новый ID.
- Один экземпляр сервера обслуживает несколько клиентов. Несколько серверных процессов
  с одной SQLite запрещены блокировкой. Потеря volume уничтожает журнал защиты от повторов.
- HTTPS нужен и со статическим ключом: владелец ключа получает право публикации. Обычный
  HTTP разрешён в конфигурации только для `127.0.0.1`, `localhost` и `::1` в режиме `bearer`.
- Эта инструкция относится к клиентам, поддерживающим статический Authorization header.
  Она не подтверждает совместимость с ChatGPT web или автоматизацией по расписанию.
  Исходный OAuth-сценарий сохранён в [chatgpt.md](chatgpt.md).
