# Разработка kilo-man

Kilo-man — координатор разработки на Go. ТП — подключённый проект, над которым работает программа. Для первого сквозного опыта используется отдельный тестовый ТП. Сам КМ до этого разрабатываем ручным процессом.

- Требования к программе находятся в [ТЗ](docs/spec.md). Принятые доработки оформляются в [журнале изменений](docs/changes/README.md).
- Перед работой над issue прочитай её критерии, [карту компонентов](docs/design/overview.md) и относящиеся к ней [решения](docs/decisions/0001-coordinator.md).
- Рабочая ветка проекта — `develop`, релизная — `main`. План и задачи готовятся в отдельных ветках. В ручном цикле PR принимает владелец.
- Стек задаёт этот проект: Go, SQLite, GitHub и Kilo CLI. Первая задача каркаса настраивает `make deps`, `make build`, `make test`, `make lint`, `make check` и CI.
- Проверка на историческом баге использует отдельную копию pipeline-runner. Условия воспроизведения указаны в [протоколе](docs/km-evaluation.md).
- Общие роли architect, spec-reviewer, planner, developer и reviewer устанавливаются из dev-pipeline. [Роли исходной редакции](https://github.com/MinistrBob/dev-pipeline/tree/b3e213134eab12c597db842562a17a8fb66d2af3/agents) · [Установка и ручной цикл](https://github.com/MinistrBob/dev-pipeline/blob/b3e213134eab12c597db842562a17a8fb66d2af3/docs/process.md)
