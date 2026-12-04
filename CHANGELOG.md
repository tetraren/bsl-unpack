# Changelog

## [1.0.0] - 2026-12-04
- Полный переход на чистый Go + `ibcmd-rs` (Rust) без Python и `v8unpack`.
- Потоковый импорт `--stream-stdout` (in-memory обработка без лишних временных файлов) и инкрементальное обновление `--use-cache` с SQLite-кэшем (`sync.db` v4).
- Подкоманды `unpack`, `pack`, `export-xml`, `extract`, `reindex`, структурированный `--json-progress`.
- Режим `--ignore-errors` с классификацией поврежденных записей данных и предупреждением при обратной сборке.
- Добавлены `LICENSE` (GNU LGPL v3.0), `AUTHORS.md`, `README.md`.
