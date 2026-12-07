# Changelog

## [1.1.1] - 2026-12-07
- Исправлено построение `ConfigDumpInfo.xml` для расширений `.cfe` (`BuildExtensionConfigDumpInfo` в `internal/codec/postprocess.go`): добавлена рекурсивная индексация вложенных дочерних объектов (`Children`, например `Catalog.*.Command.*`) в карту родителей, чтобы их активы (такие как `CommandModule.bsl`) не давали ошибку `неизвестная запись расширения`.

## [1.1.0] - 2026-12-06
- Добавлена подкоманда `patch <проект> <CF/CFE> --list-file <файл> [--merge-settings <файл>] [--platform <версия>] [--force] [--json-progress]` поверх `ibcmd-rs 0.4.4` (`cf bootstrap --partial` + `cf verify`).
- Убран хардкод `--platform 8.5.1` в `pack` и `patch`: версия платформы автоопределяется по `Configuration.xml` (`2.21` -> `8.5.1`, иначе `8.3.27`) и может быть переопределена флагом `--platform`.

## [1.0.0] - 2026-12-04
- Полный переход на чистый Go + `ibcmd-rs` (Rust) без Python и `v8unpack`.
- Потоковый импорт `--stream-stdout` (in-memory обработка без лишних временных файлов) и инкрементальное обновление `--use-cache` с SQLite-кэшем (`sync.db` v4).
- Подкоманды `unpack`, `pack`, `export-xml`, `extract`, `reindex`, структурированный `--json-progress`.
- Режим `--ignore-errors` с классификацией поврежденных записей данных и предупреждением при обратной сборке.
- Добавлены `LICENSE` (GNU LGPL v3.0), `AUTHORS.md`, `README.md`.
