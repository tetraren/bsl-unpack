# BSLunpack

Быстрый распаковщик и упаковщик бинарных файлов конфигураций и расширений 1С (`.cf`, `.cfe`) на Go + `ibcmd-rs` (Rust) без Python и без установленной платформы 1С.

[![Windows x64](https://img.shields.io/badge/OS-Windows%20x64-0078d4)](#как-собрать-самому)
[![Go + Rust](https://img.shields.io/badge/Stack-Go%20%2B%20Rust-00add8)](#как-собрать-самому)

Используется в составе **[1c-bsl-mcp-suite](https://github.com/tetraren/1c-bsl-mcp-suite)** и **[bsl-sync-client](https://github.com/tetraren/bsl-sync-client)** для прямого подключения `.cf` / `.cfe` к ИИ-агентам.

---

## Ключевые особенности

- **Без Python и без платформы 1С** - нативный движок `ibcmd-rs` с параллельным декодированием и потоковым выводом `--stream-stdout` (in-memory постобработка без лишних временных файлов).
- **Инкрементальное кэшированное обновление (`--use-cache`)** - при повторной распаковке нового `.cf`/`.cfe` сравнивает хэши в SQLite (`sync.db`) и переписывает на диске только изменившиеся файлы.
- **Устойчивость к старым и частично поврежденным файлам** - поддержка форматов CF до 8.3.27 и режим `--ignore-errors` с классификацией проблемных записей (пропускает битые потоки данных, не блокируя распаковку остальных объектов).
- **Экспорт в XML и JSON-прогресс** - подкоманда `export-xml` для последующего импорта в EDT и `--json-progress` для интеграции с GUI и скриптами.

---

## Быстрый старт (самостоятельный запуск)

```powershell
# 1. Распаковать конфигурацию или расширение в папку (режим по умолчанию)
.\bslunpack.exe unpack .\MyConfig.cf .\my-project

# 2. Обновить ту же папку после выхода новой версии CF (быстро, только изменения)
.\bslunpack.exe unpack .\MyConfig_v2.cf .\my-project --use-cache
```

Что делает этот запуск: первая команда распаковывает бинарный `.cf` или `.cfe` встроенным Rust-движком `ibcmd-rs` в дерево исходников `.bsl` и `.xml` внутри `.\my-project` (без установленной 1С и без Python). Вторая команда сравнивает хэши с локальным кэшем и перезаписывает на диске только изменившиеся файлы. Если старый `.cf` содержит битые потоки данных, добавьте флаг `--ignore-errors`.

---

## Справка по ключам командной строки

```bash
# Распаковать CF/CFE в каталог проекта (с кэшем и пропуском битых записей)
bslunpack unpack Config.cf ./project --use-cache --ignore-errors

# Обратная сборка в CF/CFE
bslunpack pack ./project Config_out.cf

# Экспорт в XML (для импорта в EDT)
bslunpack export-xml Config.cf ./xml-out --ignore-errors --json-progress

# Выборочное извлечение путей из CF/CFE
bslunpack extract Config.cf ./out CommonModules/MyModule/Ext/Module.bsl

# Переиндексация локальной БД кэша
bslunpack reindex ./project
```

### Подкоманды и флаги

| Подкоманда / Флаг | Описание |
|---|---|
| `unpack <cf/cfe> <project>` | Распаковка конфигурации/расширения в рабочий каталог |
| `pack <project> <cf/cfe>` | Упаковка каталога обратно в `.cf` / `.cfe` |
| `export-xml <cf/cfe> <dir>` | Экспорт конфигурации в формат XML |
| `extract <cf/cfe> <dir> <path>...` | Выборочное извлечение указанных файлов |
| `reindex <project>` | Переиндексация кэша файлов проекта |
| `--use-cache` | Инкрементальное обновление с использованием кэша SQLite |
| `--db <path>` | Путь к файлу БД кэша (например `sync.db`) |
| `--ignore-errors` | Пропускать поврежденные записи данных с отчетом о пропусках |
| `--force` | Принудительная упаковка (в т.ч. при неполной распаковке) |
| `--json-progress` | Вывод структурированного прогресса в JSON построчно |

---

## Как собрать самому

Требования: Go 1.25+, Rust toolchain (если нужно пересобрать движок `ibcmd-rs`).

```powershell
# Сборка только Go-клиента (dist\bslunpack.exe)
.\build.ps1

# Полная сборка вместе с Rust-движком ibcmd-rs (dist\codec\engine\ibcmd-rs.exe)
.\build.ps1 -BuildEngine

# Тесты
go test ./...
```

---

## Благодарности и лицензия

- **[Untru/ibcmd-rs](https://github.com/Untru/ibcmd-rs)** - ядро декодирования контейнеров 1С на Rust.
- **Saby / v8unpack** - документация и исследования внутреннего бинарного формата `.cf` / `.cfe`.
- **[1c-syntax/bsl-language-server](https://github.com/1c-syntax/bsl-language-server)** - последующий анализ распакованного кода BSL.

См. файл `LICENSE` в корне репозитория и общие уведомления в [1c-bsl-mcp-suite](https://github.com/tetraren/1c-bsl-mcp-suite).
