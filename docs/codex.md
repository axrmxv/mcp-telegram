# Подключение Codex

Codex подключается к отдельно запущенному серверу по Streamable HTTP. Для
локального запуска удобен `AUTH_MODE=bearer`: клиент передаёт общий MCP-ключ,
OAuth-провайдер не требуется. Для редакторского процесса включите
[согласование в Telegram](telegram-approval.md).

## 1. Подготовьте сервер

Скопируйте [.env.example](../.env.example) в `.env`, если файла ещё нет.
Заполните токен Telegram-бота, числовой ID тестового канала, токен Telegraph
и отдельный случайный `MCP_BEARER_TOKEN`. Бот должен быть администратором канала
с правом публикации. Секреты вводите в локальном редакторе.

```dotenv
AUTH_MODE=bearer
MCP_BEARER_TOKEN=REPLACE_WITH_RANDOM_SECRET
APP_PORT=8085
PUBLIC_BASE_URL=http://127.0.0.1:8085
```

Для MCP-ключа сгенерируйте 32 случайных байта. В PowerShell 7:

```powershell
[Convert]::ToHexString([Security.Cryptography.RandomNumberGenerator]::GetBytes(32))
```

В Bash: `openssl rand -hex 32`. Сохраните результат в `.env`; не используйте
токен бота повторно. Сервис принимает 32–512 ASCII-символов Bearer token
без пробелов и переводов строк. Длина сама по себе не обеспечивает случайность.

Запустите Docker Desktop/Engine, затем из корня проекта:

```sh
docker compose up -d --build --wait bridge
docker compose ps
curl --fail http://127.0.0.1:8085/healthz
```

В PowerShell вместо `curl` можно вызвать
`Invoke-RestMethod http://127.0.0.1:8085/healthz`. Ожидается `{"status":"ok"}`.
Health проверяет процесс и SQLite, но не права бота или внешние API.

При другом `APP_PORT` измените порт и в `PUBLIC_BASE_URL`, и в адресе клиента.
Для VPS используйте HTTPS по [инструкции развёртывания](deploy.md).

Без Docker и при установленном Go доступен локальный запуск:

```sh
go run ./cmd/mcp-telegram serve-local
```

Он слушает только `127.0.0.1:8085` и использует `DATABASE_PATH` из `.env`.
Запуск бинарника без аргументов слушает `:8000`. `PUBLIC_BASE_URL` не меняет
адрес прослушивания. Локальная БД и Compose volume — разные журналы: при
переключении между ними история защиты от повторов не переносится автоматически.

## 2. Передайте MCP-ключ клиенту

Клиентская переменная `TELEGRAM_MCP_ACCESS_TOKEN` должна содержать то же значение,
что серверная `MCP_BEARER_TOKEN`. Файл `.env` сервера не становится окружением Codex.

В PowerShell 7 введите ключ без отображения:

```powershell
$mcpSecret = Read-Host 'MCP Bearer token' -AsSecureString
$mcpPlain = [System.Net.NetworkCredential]::new('', $mcpSecret).Password
[Environment]::SetEnvironmentVariable('TELEGRAM_MCP_ACCESS_TOKEN', $mcpPlain, 'User')
$env:TELEGRAM_MCP_ACCESS_TOKEN = $mcpPlain
Remove-Variable mcpPlain, mcpSecret
```

Переменная пользователя не является защищённым хранилищем секретов. Ограничьте
доступ к учётной записи. Полностью перезапустите desktop-приложение после изменения
окружения; CLI запускайте из терминала, где переменная уже задана.

## 3. Зарегистрируйте сервер

Добавьте секцию к существующему `~/.codex/config.toml`, сохранив остальные
настройки. На Windows этот путь находится в `%USERPROFILE%\.codex\config.toml`.

```toml
[mcp_servers.telegram]
url = "http://127.0.0.1:8085/mcp"
bearer_token_env_var = "TELEGRAM_MCP_ACCESS_TOKEN"
tool_timeout_sec = 180
```

Для VPS замените URL на свой `https://mcp.example.com/mcp`.
`bearer_token_env_var` — имя переменной, а не значение ключа.

Альтернатива через CLI:

```sh
codex mcp add telegram --url http://127.0.0.1:8085/mcp --bearer-token-env-var TELEGRAM_MCP_ACCESS_TOKEN
codex mcp list
```

Используйте один способ регистрации. `codex mcp login` относится к OAuth и
для этого режима не нужен. Поддерживаемые параметры приведены в
[официальном руководстве MCP](https://learn.chatgpt.com/docs/extend/mcp?surface=cli).
Вариант через меню приложения описан в [руководстве пользователя](user-guide.md).

## 4. Проверьте подключение

Попросите Codex вызвать `get_publication_status` для ID `connection-check`,
ничего не публикуя. Если такого выпуска нет, ответ `publication_not_found`
подтверждает прохождение транспорта и авторизации. Для существующего ID вернётся
его статус. Ошибка `401` означает проблему с ключом, а не отсутствие публикации.

При включённом согласовании доступны пять инструментов публикации:
`preview_publication`, `submit_publication_for_review`, `publish_publication`,
`publish_digest`, `get_publication_status`. `publish_digest` в этом режиме
отказывает в прямой отправке. Без согласования инструмент `submit_publication_for_review`
не регистрируется, остальные четыре доступны.

При [подключении пользовательской сессии](reader.md) также доступны
`list_telegram_sources`, `read_telegram_messages` и `download_telegram_attachment`.
Учитывайте, что все клиенты с действующим ключом получат доступ к разрешённым
источникам. Для доступа к бинарным файлам клиент должен поддерживать MCP-ресурсы.

### Предпросмотр статьи

Передайте в `preview_publication`:

```json
{
  "title": "Как работает редакторское согласование",
  "article_text": "Редактор получает черновик через бота.\n\nПубликация начинается после проверки и согласования.",
  "announcement": "Статью и пост можно проверить и исправить прямо в Telegram."
}
```

Проверьте `chat_id`, заголовок, `paragraphs` и пост. Подпись «Читать статью»
добавляется сервером; URL появится только после публикации. Предпросмотр ничего
не отправляет, включая личный чат редактора.

### Первая публикация

При включённом согласовании передайте те же три поля и постоянный
`publication_id`, например `editorial:example:01`, в `submit_publication_for_review`.
Сервер сразу создаст статью Telegraph; редактор получит в боте пост со ссылкой
на неё и сможет внести правки. Необязательное поле `image_url` добавляет картинку
по публичной HTTPS-ссылке (лимит подписи со ссылкой — 1024 символа). После нажатия
«Опубликовать» запросите статус и сверьте статью и пост по квитанции.
Полный сценарий: [согласование и правки](telegram-approval.md).

При `TELEGRAM_APPROVAL_REQUIRED=false` вызов `publish_publication` сразу создаёт
статью и пост; подтверждение пользователя должно произойти в MCP-клиенте.

Для повторов сохраняйте **исходные** ID и поля MCP-запроса, включая пробелы.
В режиме согласования сервер использует сохранённую редакторскую версию;
подстановка исправленного текста вместо исходного запроса даст конфликт.
Сначала прочитайте статус. Если клиент запрещает повтор, не обходите его
ограничение другим ID: проверяйте уже созданные материалы и журнал.

## Ротация ключа и диагностика

- После замены `MCP_BEARER_TOKEN` пересоздайте сервис:
  `docker compose up -d --force-recreate --wait bridge`. Обычный `restart`
  не перечитывает `env_file`.
- Обновите переменную клиента и перезапустите Codex.
- Без ключа `/mcp` должен возвращать `401`. В режиме `bearer` OAuth discovery
  возвращает `404`; это ожидаемо.
- Статический ключ общий для всех инструментов и не имеет срока действия.
  Один экземпляр сервера обслуживает один канал и одного назначенного редактора.
- При `needs_review`, `unknown` или `partial` используйте
  [восстановление](recovery.md). Потеря БД уничтожает историю защиты от повторов.
- Успешное подключение Codex не подтверждает работу ChatGPT web или расписания:
  для них нужна [отдельная проверка](chatgpt.md).
