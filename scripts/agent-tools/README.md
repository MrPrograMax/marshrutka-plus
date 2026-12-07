# Serena и OpenSpec в Cloud

Обёртка запускает Serena как дочерний процесс и использует MCP Python SDK по stdio. Вызывай её через shell. Native MCP-инструменты и перечитывание проектных skills зависят от клиента Codex. Установка CLI и генерация файлов skills сами по себе их не активируют.

## Установка

После переноса запускай из корня проекта:

```bash
bash scripts/agent-tools/install.sh
source scripts/agent-tools/cloud-env.sh
```

По умолчанию файлы инструментов находятся в `/workspace/work/serena-cloud`. Чтобы выбрать другой каталог вне checkout, задай абсолютный `SERENA_CLOUD_ROOT` перед установкой и используй его при вызовах. Установщик рассчитан на Linux x86_64 с Bash, Git, curl, tar, sha256sum, uv и Node/npm. Проверочная среда использовала uv 0.13.9, Node 24.22.3 и npm 11.19.1.

| Компонент | Версия и источник |
| --- | --- |
| Python | CPython 3.12.14, выбран через uv |
| Serena | 2.1.0, официальный `oraios/serena`, SHA `5e4f5cd173c7ff3eed37ee3f1de6c266b937c5dc`, зависимости из upstream `uv.lock` |
| Python SDK | `mcp==2.2.0`, `mcp-types==2.2.0`, `anyio==4.13.0` из lockfile Serena |
| Go и gopls | Go 1.26.0 с проверкой SHA-256, `golang.org/x/tools/gopls@v0.21.1` |
| OpenSpec | `@fission-ai/openspec@1.17.0` из npm, зависимости зафиксированы в `package-lock.json` |

## Вызовы Serena

Для рабочего checkout дождись появления `.serena/project.yml`. Bridge требует этот файл, копирует его во временный каталог для метаданных Serena и активирует ровно один явно заданный путь. Кэш Serena и служебные записи остаются за пределами checkout. Локальные настройки `project.local.yml` не загружаются. Для следующих команд после переноса:

```bash
bridge() {
  "$SERENA_CLOUD_ROOT/venv/bin/python" /workspace/marshrutka-plus/scripts/agent-tools/serena-bridge.py \
    --project /workspace/marshrutka-plus "$@"
}
bridge instructions
bridge list
bridge schema find_symbol
bridge call find_symbol '{"name_path_pattern":"guideMatches","relative_path":"internal/web/guide.go"}'
bridge batch - <<'JSON'
[
  {"name":"find_symbol","arguments":{"name_path_pattern":"guideMatches","relative_path":"internal/web/guide.go"}},
  {"name":"find_referencing_symbols","arguments":{"name_path":"guideMatches","relative_path":"internal/web/guide.go"}}
]
JSON
```

Можно передать путь к JSON-файлу вместо `batch -`. Обёртка использует инструкции из MCP initialize и вызывает `initial_instructions`, если инструмент опубликован сервером. Параметр `--timeout` задаёт лимит на каждый MCP-запрос, по умолчанию 60 секунд. Результаты поступают в stdout в JSON. При неизвестном инструменте, таймауте или MCP `isError` обёртка останавливает пакет, печатает причину в stderr и завершается с ненулевым кодом. Уже выполненные операции пакета не откатываются.

Для REPL выбери `--interface repl` перед подкомандой. Используй `list` и `schema serena_repl`, поскольку набор инструментов зависит от конфигурации. Все вызовы внутри пакета используют один процесс и один ID сессии из инструкций Serena. При новом запуске начинается новая сессия. Возвращай результат последним выражением. В Serena 2.1.0 вывод через `print()` попадает в канал протокола.

```bash
bridge --interface repl batch - <<'JSON'
[
  {"name":"serena_repl","arguments":{"code":"bridge_example = 41"}},
  {"name":"serena_repl","arguments":{"code":"bridge_example + 1"}}
]
JSON
```

Сохраняй проектные исключения и правила Git. Bridge дополнительно исключает `.local/`, `.pilot/`, файлы `.env*`, каталоги `secrets/` и распространённые имена и расширения ключей из поиска Serena. Игнорирование файлов не ограничивает права процесса. Используй только доверенные вызовы и REPL-код. Не передавай секреты как аргументы и не читай их через REPL. Запуск использует stdio с выключенной панелью. Переключение проекта и открытие панели через bridge зарезервированы.

## OpenSpec

Вызывай `openspec --version`, `openspec doctor` и `openspec list` из корня checkout. Используй существующие `spec-driven` и шесть skills Codex. Команда `openspec init` при переносе не нужна.

Для проверки установки и навигации по Go-коду запусти `bash scripts/agent-tools/check.sh`. Нужен `jq`.
