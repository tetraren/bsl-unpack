# BSL Unpack

Портативная сборка Windows x64 поддерживает `unpack`, `pack`, `reindex` и выборочную распаковку `extract`. Рядом с EXE должен находиться каталог `codec` со встроенной средой Python, адаптером Saby и XML-компилятором ibcmd-rs 0.4.1. Для работы достаточно локального диска и этого комплекта.

```powershell
.\bslunpack.exe unpack .\TestBSL.cf .\project
.\bslunpack.exe unpack .\TestBSL.cf .\project --use-cache
.\bslunpack.exe pack .\project .\output.cf
```

В Проводнике можно перетащить один CF/CFE или папку проекта прямо на `bslunpack.exe`. Например, файл `D:\Исходники\ERP.cf` распакуется в `D:\Исходники\ERP\`. Папка `D:\Исходники\МоёРасширение\` соберётся рядом в `МоёРасширение.cfe`. Расширение результата определяется по `Configuration.xml`.

При запуске с одним путём существующий результат требует подтверждения `y/n`. Ответ `n` завершает команду, `--force` пропускает вопрос. Запрос выводится в stderr, поэтому stdout при `--json-progress` содержит только JSON-события.

По умолчанию SQLite создаётся рядом с EXE в `bsl-sync-data\sync.db`. Команды `unpack`, `pack` и `reindex` принимают `--db` и `--json-progress`. Без `--use-cache` распаковка пересчитывает локальный индекс. При включённом кэше после офлайн-правок выполните `reindex`. В явной команде `pack` для перезаписи нужен `--force`. Ошибка проверки сохраняет прежний результат.

`extract <CF/CFE> <новая папка> <путь файла>... [--json-progress]` выгружает один или несколько файлов по их относительным путям в XML-проекте. Режим не открывает SQLite. Для получения контекста он читает контейнер, после чего создаёт только запрошенные файлы. Служебный `ConfigDumpInfo.xml` доступен в полной распаковке.

Рабочий формат проверен на паре примеров платформы 8.5.1.1343, XML 2.21. Сборка читает полное рабочее дерево, проверяет структуру контейнера и сравнивает повторно выгруженные файлы до публикации. Версии в служебном ConfigDumpInfo.xml генерируются заново. Используется контейнер format15. Поддержка всех типов метаданных, многогигабайтных файлов поставки и больших ERP требует отдельных испытаний. Кодек использует временное дерево XML. [Контракт и границы поддержки](SQLITE-CONTRACT.md)

## Сборка Windows CLI

Требуются Go 1.27 и соседний каталог `BSLSyncClient`, содержащий общий пакет `projectindex`. Сборка и тесты выполняются из каталога `BSLunpack`.

```powershell
.\build.ps1 -CodecArchives C:\deps\saby -EngineArchive C:\deps\ibcmd-rs-0.4.1.zip -EngineSource C:\deps\ibcmd-rs-0.4.1-source.zip
go test ./...
```

Для сборки нужны Python 3.12, Git, Rust с Cargo и компилятор C для выбранного Windows x64 toolchain. В `-CodecArchives` передайте каталог с `python-3.12.10-embed-amd64.zip` и wheel-пакетами v8unpack 1.2.15, tqdm 4.67.1 и colorama 0.4.6. `-EngineArchive` принимает Windows x64 MSVC ZIP выпуска, `-EngineSource` принимает ZIP исходников тега v0.4.1. Скрипт проверяет SHA-256 архивов и собирает ibcmd-rs с исправлениями ERP и поддержкой выборочной выгрузки. Результат находится в `dist`. Проверка поставки и штатной платформы выполняется скриптом `tests/portable_cli.py --platform <путь к ibcmd.exe>`. [Выпуск ibcmd-rs v0.4.1](https://github.com/Untru/ibcmd-rs/releases/tag/v0.4.1)

## Проверка кодека

Для разработчика нужны Python 3.12, пакет `tqdm` и официальный wheel `v8unpack-1.2.15-py3-none-any.whl`. Скрипт подготовки сверяет SHA-256 и разворачивает ядро с исправлениями в новый каталог. Путь к установленной платформе требуется только тестовому сценарию. Результаты проверок создаются в `1Cbots/.work`.

```powershell
python -m pip download --no-deps v8unpack==1.2.15 -d ../.work
python codec/prepare_saby.py ../.work/v8unpack-1.2.15-py3-none-any.whl ../.work/saby-kernel
python tests/container_pages.py ../.work/saby-kernel ../.work
python tests/codec_roundtrip.py --kernel ../.work/saby-kernel --platform 'C:\Program Files\1cv8\8.5.1.1343\bin\ibcmd.exe' --edit-assets
```

Для прогона исходных примеров без правок опустите `--edit-assets`. Дополнительная проверка физической структуры через `ibcmd-rs` включается аргументом `--ibcmd-rs <путь к exe>`. Тесты ядра работают с доверенными фикстурами `examples` в отдельном временном дереве.
