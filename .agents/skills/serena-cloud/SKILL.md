---
name: serena-cloud
description: Поиск Go-символов и ссылок в marshrutka-plus через локальную stdio-обёртку Serena в Codex Cloud.
---

# Serena в Codex Cloud

Прочитай [инструкцию запуска](../../../scripts/agent-tools/README.md) и правила проекта в `AGENTS.md`. Если инструменты ещё не установлены, запусти `bash scripts/agent-tools/install.sh` и подключи `scripts/agent-tools/cloud-env.sh`.

Вызывай `serena-bridge.py` из shell через Python установленного venv. Это локальный stdio-клиент, который запускает дочернюю Serena. Он не добавляет native MCP-инструменты в текущую сессию Codex.

Всегда передавай `--project /workspace/marshrutka-plus`. Используй `instructions` для инструкций Serena, `list` и `schema` для определения доступных операций. Для нескольких связанных вызовов передай JSON-массив в `batch`, чтобы сохранить одну сессию. Для Go начни с `find_symbol` и `find_referencing_symbols`. При использовании REPL возвращай значение последним выражением.

Сохраняй исключения `.local/`, `.pilot/` и секретных файлов. Не читай и не передавай секреты через bridge. Для крупной функции используй существующие скиллы OpenSpec и проектную конфигурацию, как указано в `AGENTS.md`.
