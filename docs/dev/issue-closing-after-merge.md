# Закрытие issue после мержа: стадия closing, событие закрытия и флаг human.close_issue

Компоненты и пути: Диспетчер — `cmd/kilo-man/internal/dispatch/closing.go` (`closingLink`,
`closingLinks`, `closingHold`, `CloseKind`, `ResultConfirmed`, `CloseUnknown`, `resultConfirmed`,
`closing`, `closingState`, `readClosing`, `closingDeciders`, `judgeClosing`, `askClosing`,
`closingNotice`, `waitedClosing`, `closeNotice`, `closedIssue`), `merge.go` (`targetCI`,
`TargetCIClosed`), `message.go` (`firstMessage`), `admit.go` (`Admit`), `exception.go`
(`Exception.AutoClose`, `waited`), `approval.go` (`readKinds`, `coordinatorDecides`); хранилище —
`cmd/kilo-man/internal/store/closure.go` (`issue_closures`, миграция 6, `ResultConfirmed`,
`ClosingAsked`, `ClosingConfirmed`, `Closure`), `history.go` (`StageClosing`); связь с GitHub —
`cmd/kilo-man/internal/github/close.go` (`CloseIssue`, `PullRequestCommits`), `issue.go`
(`Issue.StateReason`), `poll.go` (`EventClosed`, `EventReopened`), `checks.go` (`Check.CompletedAt`,
`CI.CompletedAt`), `pull.go` (`PullRequest.Title`, `PullRequest.Body`); политика —
`cmd/kilo-man/internal/policy/policy.go` (`FlagCloseIssue`, `decided`); команды —
`cmd/kilo-man/main.go` (`exceptionOf`); панель — `cmd/kilo-man/internal/web/reader.go`
(`StageLabel`), `templates/card.html`.

## Что случилось

До #64 успех обязательных проверок push на коммите мержа завершал задачу (`done`), а задание
developer требовало писать в теле PR «Closes #N». GitHub закрывает issue по такой ссылке при
мерже — раньше, чем CI целевой ветки что-либо сказал о результате, — и зависимые задачи
разблокировались по `done` независимо от состояния issue. Преждевременное и отменённое закрытие
никто не замечал.

## Как распознать

- `merge` или `dispatch` вернул стадию `closing` с причиной «результат подтверждён: CI целевой
  ветки в <ветка> на <M> успешен» — так задумано: задача не выполнена, пока закрытие issue не
  подтверждено событием после результата.
- `needs-human` с причиной «…нужно закрытие issue владельцем (human.close_issue = true, политика
  <версия>)» и обращением вида `close_issue` — закройте issue как выполненную от учётной записи
  владельца ТП или его администратора. Строка решения не нужна: ответ — само закрытие. Обращение
  другого вида в этом ожидании (об исключении) читается как обычно.
- Причина «issue #N закрыта до подтверждения результата …», «…закрыта и открыта снова после
  результата …», «…закрыта как отменённая (not planned) …» или «…закрыта учётной записью, которая
  не решает за проект …» в `needs-human` (`unsuccessful` при `human.exception = false`) — раннее
  или отменённое закрытие ушло на разбор; потомки задачи не разблокированы.
- Причина `запрос закрытия issue отправлен, результат неизвестен` в `closing` — ответ GitHub на
  запрос закрытия потерян; следующий шаг читает состояние issue раньше любого повтора.
- Удержание допуска «ссылка закрытия в PR #N — GitHub закроет issue при мерже …: в описании PR:
  "Closes #11"» — в заголовке, описании или сообщении коммита PR стоит ключевое слово GitHub рядом
  со ссылкой на issue. Оставьте нейтральную строку «Задача: #N».

## Как правильно

1. **Состояния после мержа.** `target-ci` (ждёт обязательных проверок push на M) → `closing`
   (результат подтверждён: проверка `CI.State == success` записана, задача ждёт закрытия issue) →
   `done` (закрытие подтверждено событием закрытия после результата). `store.Confirmed` и проверка
   предшественника в очереди считают результат подтверждённым только в `done`: попытка в
   `closing`, `needs-human` или `unsuccessful` держит потомков заблокированными, закрыта issue
   предшественника в GitHub или нет. Попытки M1, стоявшие в `done` до этой правки, остаются
   подтверждёнными: записи `issue_closures` у них нет, и `Confirmed` её не требует.
2. **Момент результата.** Результат фиксируется в `issue_closures.result_at`: это время
   завершения последней обязательной проверки со стороны GitHub (`CI.CompletedAt` — `completed_at`
   задания или check run, `created_at` статуса коммита), а если GitHub не назвал ни одного — часы
   КМ. События GitHub сравниваются с этим временем (`judgeClosing`), поэтому сравнение идёт по
   часам GitHub. Закрытие в ту же секунду считается «после результата».
3. **Правило подтверждения.** Судится последнее из событий `closed`/`reopened` истории issue:
   - `closed` после результата, причина `completed` (или не названа) → подтверждение, `done`;
   - `closed` до результата → разбор «закрыта до подтверждения результата»;
   - `reopened` после результата → разбор «закрыта и открыта снова» (закрытие отменено);
   - `reopened` до результата → issue открыта, ничего не стоит, ожидание;
   - `closed` с причиной `not_planned` → разбор «закрыта как отменённая»;
   - `closed`, но в истории нет события закрытия → разбор «история не называет события»;
   - закрыл не тот, кем подтверждается (пункт 4) → разбор «учётной записью, которая не решает».
   История читается **после** issue и считается более свежим ответом: issue «закрыта», а последнее
   событие — `reopened` → открыта; issue «открыта», а последнее событие — `closed` после
   результата → закрыта (закрытие попало в зазор между двумя чтениями).
4. **Кто закрывает.** `closingDeciders(asked)`: после запроса КМ (`asked_at` заполнен) и без
   политики подтверждает любая учётная запись; иначе — только `Exception.Deciders` (владелец ТП
   и администраторы). Роли КМ пишут под учётной записью владельца ТП
   ([human-decision-answer-format](human-decision-answer-format.md), пункт 10), поэтому в ручном
   режиме закрытие от имени владельца — это и есть событие от решающей учётной записи.
5. **Режимы по флагу.** Вид обращения — имя флага политики, `close_issue` (`CloseKind =
   policy.FlagCloseIssue`), как `pr`, `protected` и `exception`: смена режима во время ожидания
   узнаётся по нему (`coordinatorDecides(latest.Kind)`), поэтому «короткое» имя виду давать
   нельзя. `human.close_issue` опущен или `true` — человек: с политикой попытка
   переходит в `needs-human` (метка → обращение вида `close_issue` с событием доставки → стадия), шаг
   `waitedClosing` читает GitHub, а не обсуждение; без политики (установка M1) — стадия `closing`
   без метки и обращения, issue закрывает оператор. `human.close_issue = false` — КМ:
   `ClosingAsked` записывает запрос **до** отправки, `CloseIssue` просит GitHub закрыть issue как
   выполненную, затем состояние читается снова и подтверждается событием. Потерянный ответ
   (`github.ErrCloseUnknown`) — причина `CloseUnknown`, попытка остаётся в `closing`; следующий
   шаг читает issue: закрыта — подтверждение без второго запроса, открыта — запрос повторяется
   (первый до GitHub не дошёл). Отказ GitHub (`ErrCloseRefused`, права, 404) — ошибка шага, попытка
   остаётся в `closing`. Флаг выключили, пока попытка ждёт владельца: обращение отзывается, метка
   снимается, попытка возвращается в `closing` с «решение КМ: human.close_issue = false», и шаг
   закрывает issue сам. Включили обратно — ждёт владельца.
6. **Что переживает рестарт.** Запись `issue_closures` (коммит мержа, момент результата, время
   запроса КМ, подтвердившее событие с автором и временем), записи журнала о `closing`,
   `needs-human` и `done`, открытое обращение вида `close_issue` и его событие доставки. Шаг после
   перезапуска ничего не воспроизводит: он читает issue и историю и судит по записи результата;
   закрытие, случившееся до перезапуска, подтверждается первым же шагом. Перезапуск в `done` ничего
   не читает. Подтверждение идёт двумя записями (`ClosingConfirmed`, затем стадия `done`); шаг,
   оборванный между ними, находит то же событие и завершает задачу без повтора.
7. **Раннее закрытие при идущем CI.** `targetCI` на каждом шаге, пока проверки не успешны, читает
   состояние issue: закрытая issue уходит к человеку сразу (`TargetCIClosed`), не дожидаясь
   завершения проверок. Дальше — существующий путь исключения: обращение при `human.exception =
   true`, завершение без успеха при `false`. `approve` возвращает попытку в прежнюю стадию; если
   issue не переоткрыли, следующий шаг видит то же закрытие и уходит на тот же разбор с тем же
   текстом — закройте задачу (`reject`) или переоткройте issue и закройте её после результата.
8. **Ссылки закрытия.** Задание developer (`firstMessage`) просит нейтральную строку «Задача: #N»
   и запрещает ссылки закрытия. Допуск (`Admit`) читает заголовок и описание PR
   (`PullRequest.Title`, `Body`) и сообщения коммитов (`PullRequestCommits`) и удерживает мерж
   причиной `closingHold` — как файлы вне разрешённых путей: удержание в `reviewed`, без
   обращения, пока тексты не исправят. Детектор `closingLink`: ключевое слово GitHub (close,
   closes, closed, fix, fixes, fixed, resolve, resolves, resolved, без учёта регистра), затем
   разделители — пробелы, двоеточие или запятая, — затем ссылка: `#N`, `owner/repo#N` или
   `https://github.com/…/issues/N`. Ключевое слово в другом смысле («fixed the parser, see #11»)
   не считается: ссылка должна идти сразу за словом. Грабли: `owner/repo#N` — это **один** слэш;
   шаблон вида `(?:[A-Za-z0-9_.-]+/)*#N` к нему не подходит, нужен необязательный элемент
   `owner/repo` целиком: `(?:[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)?#[0-9]+`. Проверяйте таблицей
   (`TestClosingLinksReadsWhatGitHubLinksAnIssueBy`), а не глазами: три неверных шаблона подряд
   выглядели правдоподобно.
9. **Адаптер: два новых метода клиента.** `CloseIssue` — `PATCH /repos/{o}/{r}/issues/{n}` с
   телом ровно `{"state":"closed","state_reason":"completed"}`: единственная новая запись в
   GitHub от этой задачи. 422, 405 и 409 — `ErrCloseRefused` (ничего не закрыто); 5xx, таймаут,
   транспорт и ответ, из которого не видно закрытия, — `ErrCloseUnknown`; 401/403, 404 и лимит —
   как у остальных методов. `PullRequestCommits` — чтение `GET /pulls/{n}/commits`, сообщения
   коммитов от старого к новому, для детектора ссылок закрытия; пишет ничего. Оба внесены в
   список методов, закреплённый `TestTheAdapterHasNoWayToTagOrToRelease` (решение координатора
   2026-12-17: чтение нужно для критерия о ссылках в коммитах и прод-деплой запустить не может).
   Прод-действий по-прежнему нет — до M6-03.
10. **Панель.** Стадия `closing` — «Ожидание закрытия issue», есть в фильтре списка. Вопрос вида
    `close` показывается в «Вопрос владельцу» со ссылкой «открыть issue в GitHub» и без просьбы
    написать строку решения. `resolution` для попытки без успеха виды `close` не читает: решением
    по нему попытка не завершается.
11. **Остаточные ограничения.** (а) История issue читается списком `/issues/N/events`; если GitHub
    не вернёт событие закрытия, закрытие не подтверждается и уходит на разбор. (б) В `done` КМ
    issue больше не читает: повторное открытие после подтверждения не замечается — так же, как
    было в M1. (в) Без `CompletedAt` у проверок момент результата берётся по часам КМ: закрытие
    владельцем в зазоре между завершением CI и шагом КМ на отстающих часах выглядит ранним. (г) В
    ручном режиме без политики нет ни метки, ни обращения — ожидание видно только в панели.
    (д) `DELETE` метки `status:needs-human` после закрытия уходит и в автоматическом режиме, где
    метки не было. (е) Правило GitHub, в какую именно ветку нужно влить PR, чтобы ссылка закрытия
    закрыла issue (ветка по умолчанию или база PR), здесь не проверялось: допуск запрещает ссылки
    при любой базе. (ж) Обращение вида `close_issue` предлагает единственное решение `approve`; отказ
    возможен закрытием как отменённой — через разбор об исключении.
12. **Грабли тестов.** Политика для тестов закрытия — `closingPolicy(auto)`: `AutoMerge: true`,
    иначе мерж ждёт одобрения. Политику меняют до `f.restart()`: диспетчер читает `Config.Exception`
    при создании. Закрытие в фейке — `f.gh.closed(actor, reason, at)`/`f.gh.reopened`, время — не
    раньше `time.Now()` после шага результата (без `CompletedAt` у проверок момент результата —
    часы КМ). В CLI-тестах серверу нужны маршруты `/issues/N/events`, состояние в `/issues/N` и
    `/pulls/N/commits`; событие закрытия ставьте на час вперёд. `Confirmed()` проверяется без
    отрицания для «false»: `err != nil || confirmed` — ошибка, когда подтверждено. Расхождение
    формата в чужом пакете ищется тем же диагностическим тестом
    ([make-only-shell](make-only-shell.md), пункт 2): путь относительный, из `dispatch` —
    `../../main_test.go`; после правки тест удаляется вместе с импортами `go/format` и `os`.

Проверки: `policy/policy_test.go` (`TestLoadReadsTheFlagOfTheClosingOfTheIssue`),
`cmd/kilo-man/exception_test.go` (`TestExceptionOfThePolicy`), `store/closure_test.go`
(`TestClosureKeepsTheResultTheRequestAndTheConfirmingEvent`), `store/migration_test.go` (миграция
6 поверх базы M1), `github/close_test.go` (`TestCloseIssue`,
`TestCloseIssueWithoutAnAnswerIsUnknown`, `TestCloseIssueRefusesWhatCannotBeAsked`,
`TestPullRequestCommits`), `github/checks_test.go`
(`TestRequiredChecksNameTheTimeTheResultStands`), `github/production_test.go`
(`TestTheAdapterHasNoWayToTagOrToRelease`), `dispatch/closing_test.go`
(`TestClosingLinksReadsWhatGitHubLinksAnIssueBy`, `TestAdmissionHoldsAMergeThatWouldCloseAnIssue`,
`TestClosingByTheOwnerWaitsForTheEventAndClosesNothing`,
`TestClosingByTheCoordinatorHappensOnceAndIsCheckedAgainstGitHub`,
`TestTheFlagOfTheClosingTurnedOffEndsTheWaitForTheOwner`,
`TestAnIssueClosedBeforeTheResultGoesToTheHuman`, `TestAClosingThatDoesNotStandGoesToTheHuman`,
`TestJudgeClosingCountsOnlyAClosingAfterTheResult`), `dispatch/dispatch_test.go`
(`TestFirstAssignmentMessageNamesIssueSpecAndWorkplace` — нейтральная ссылка),
`dispatch/merge_test.go` (`TestTargetChecksCompleteTheTaskOnlyWhenTheyPass`,
`TestRestartContinuesTheWaitForTheTargetChecksWithoutASecondRequest`), `queue/exception_test.go`
(`TestAClosedPredecessorWhoseIssueIsNotConfirmedClosedStandsInTheWay`), `cmd/kilo-man/main_test.go`
(`TestAdmit`, `TestMergeCommand`), `cmd/kilo-man/merge_policy_test.go`
(`TestRegisteredProjectMergesAfterTheApprovalAndTouchesNoProductionPath`), `web/closing_test.go`
(`TestCardShowsTheWaitForTheClosingOfTheIssue`).
