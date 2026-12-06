# 0002. Подключение dev-pipeline

Исходный снимок — `ae588f2`. На нём были ТЗ и шаблоны GitHub. Go-модуль, Makefile и CI добавлены при подключении.

## Решение

КМ разрабатывается ручным циклом dev-pipeline. Рабочая ветка — `develop`, релизная — `main`. Код обычной задачи идёт в `develop` через PR. Разработчик и CI используют одни и те же цели Make. Reviewer сверяет критерии задачи с кодом и тестами на актуальном SHA. PR принимает владелец.

Начальная проверка охватывает сборку CLI, тесты вызова, форматирование, `go vet` и поиск секретов. Права ролей Kilo, CI на GitHub, цикл первой issue и выкладка через Docker Compose входят в сквозную проверку. [Процедура подключения](https://github.com/MinistrBob/dev-pipeline/blob/e229eaf41c8b3084efdd1abf2dcc63c534827f51/docs/adoption.md) · [Порядок для агента](https://github.com/MinistrBob/dev-pipeline/blob/e229eaf41c8b3084efdd1abf2dcc63c534827f51/docs/adoption-agent.md)
