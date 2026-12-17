# Версионированные миграции не заменяют прежнее дополнение столбцов

Компоненты и пути: Хранилище SQLite — `cmd/kilo-man/internal/store/schema.go` (`migrate`,
`applyMigration`, `migrations`), `cmd/kilo-man/internal/store/history.go` (`migrateColumns`); тесты
`cmd/kilo-man/internal/store/meta_test.go` (`TestSchemaWithoutMigratedColumnsIsRefusedByName`,
`TestDatabaseBeforeTheMarksOfTheCallGetsTheColumns`), `cmd/kilo-man/internal/web/reader_test.go`
(`stripColumns`), `cmd/kilo-man/internal/store/migration_test.go` (`m1Schema`).

## Что случилось

С M2-01 (#56) изменения схемы после M1 записываются в `schema_migrations` и применяются один раз.
Первая мысль — записать туда и прежнее дополнение столбцов M1 (`stage`, `reason`, `kind`,
`stop_checked_at`…), чтобы и оно выполнялось по записи. Но тесты прежней схемы имитируют её иначе,
чем выглядит настоящая база M1: они создают базу текущей версией (запись миграции в ней уже есть),
а потом сбрасывают столбцы и таблицу (`ALTER TABLE … DROP COLUMN`, `DROP TABLE meta`). По записи
миграция «применена», столбцов нет: `Open` их не возвращает, `OpenReadonly` отказывает с `ErrSchema`.
Падают `TestSchemaWithoutMigratedColumnsIsRefusedByName`,
`TestDatabaseBeforeTheMarksOfTheCallGetsTheColumns` и `TestFormerSchemaIsRefusedUntilTheCoordinatorMigrates`.

## Как распознать

Тест после `DROP COLUMN` ждёт от `store.Open` восстановления столбца, а получает `ErrSchema` с именем
столбца; в `schema_migrations` при этом стоит запись версии, которая этот столбец «добавляет».

## Как правильно

1. Дополнение столбцов M1 (`migrateColumns`) остаётся вне версий и выполняется при каждом открытии:
   сами столбцы говорят, чего не хватает, а повтор ничего не меняет. Это базовая схема — версия 0
   без записи.
2. Версии начинаются с 1 (`migrations` в `schema.go`) и записываются в одной транзакции с изменением.
   Проверка записи идёт в той же транзакции: два координатора, открывшие базу одновременно, применяют
   изменение один раз.
3. Тест обновления базы M1 — на настоящей копии схемы M1: `m1Schema` в `migration_test.go` —
   замороженная копия DDL на `0c3f7b8`; её не правят, когда текущая схема растёт.
4. Новую миграцию добавляют в конец `migrations`; уже записанную версию не меняют.
5. Миграция, добавляющая столбец, проверяет его наличие: `TestConnectRegistersTheProjectWithItsPolicy`
   имитирует установку M1 — открывает базу текущей сборкой и сбрасывает `schema_migrations` и
   `projects`, оставляя остальные таблицы. Повторное применение находит столбец на месте, и
   `ALTER TABLE … ADD COLUMN` падает с `duplicate column name` (#109, миграция 5): смотрите
   `pragma_table_info` перед добавлением, как в миграции 5.
