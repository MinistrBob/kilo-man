# Допуск к мержу по политике: одобрение владельца, список гейтов и защита от подмены PASS

Компоненты и пути: Диспетчер — `cmd/kilo-man/internal/dispatch/approval.go` (`PRKind`,
`ProtectedKind`, `readKinds`, `approval`, `gateRule`, `approvalWaiting`, `approvalNotice`,
`askApproval`, `waitedApproval`, `decidedApproval`, `backToReview`), `admit.go` (`GateRule`,
`AdmissionConfig.Gates`, `Decision.Gates`, `Decision.Refused`, `besideTheGates`, `gates`,
`listed`, `confirmComment`, `verdict`), `merge.go` (`mergePull`), `exception.go` (`Exception`
с полями `AutoMerge`, `AutoGates`, `Gates`, `waited`, `unanswered`, `reissue`, `decidedBy`,
`CoordinatorDecision`);
связь с GitHub — `cmd/kilo-man/internal/github/files.go` (`File`, `PullRequestFiles`);
политика — `cmd/kilo-man/internal/policy/policy.go` (`FlagPR`, `FlagProtected`, `decided`,
`Protected`, `Policy.Gates`, `gatesOf`, `inside`, `branchesOf`, `branchName`); команды —
`cmd/kilo-man/main.go` (`exceptionOf`, `gateRuleOf`); панель —
`cmd/kilo-man/internal/web/reader.go` (`resolution`, `decidedBy`).

## Что случилось

До #63 политика отказывала любое `human.*: false`, кроме `exception`; изменение гейта всегда
означало «решение владельца» без вопроса владельцу, мерж после PASS никого не спрашивал, а новый
коммит после PASS оставлял попытку в `reviewed` с удержанием, из которого нет выхода без
команды оператора. Обращения вида `pr` диспетчер не читал.

## Как распознать

- `merge` вернул стадию `needs-human` с удержанным или допустимым решением допуска и без запроса
  мержа: в обсуждении PR появилось обращение «Выполнить мерж PR #N с HEAD <SHA> …?» (вид `pr`)
  или «Разрешить изменение гейтов …?» (вид `protected`). Ответ — строка
  `kilo-man decision: <ID> approve <SHA>` в обсуждении **PR**, читает её шаг `dispatch`.
- `merge` завершил попытку без успеха с причиной «изменение гейтов отклонено КМ: операция не
  перечислена в политике (human.protected = false): …; решение КМ: human.protected = false
  (политика <версия>)» — в политике ТП выключен `human.protected`, а изменённый гейт не входит в
  ключ `gates`.
- `merge` на новом HEAD PR вернул `waiting-pr-ci` с причиной «новый цикл проверок: HEAD <SHA>»
  вместо удержания — так задумано (пункт 7).
- Удержание «FIXED по пункту … подтверждён reviewer на <старый SHA>, текущий HEAD <новый SHA>:
  новый коммит требует новых свидетельств» на новом коммите: замечание закрыто только на прежнем
  коммите, reviewer должен назвать исход пункта на новом.
- Удержание «файлы вне разрешённых путей: <прежний путь>», хотя в PR файл только появляется в
  разрешённом каталоге: PR переименовывает файл из пути вне `paths` — удаление из прежнего пути
  судится тоже (пункт 12).
- `ErrInvalid: ключ branches: рабочая и релизная ветки совпадают (…)` при загрузке политики —
  ветки названы одинаково, с учётом имени удалённого хранилища (пункт 13).
- `make lint` называет новый тестовый файл: литералы-таблицы с одной парой на строке выравниваются
  по соседним однопарным строкам; строка с несколькими парами начинается с одного пробела
  ([make-only-shell](make-only-shell.md), [human-decision-answer-format](human-decision-answer-format.md)).

## Как правильно

1. **Флаги и значения по умолчанию.** У политики три ключа, которые можно выключить (`decided`):
   `exception`, `pr`, `protected`; остальные `false` отказываются. Опущенное значение — `true`.
   `human.pr = true` (умолчание): после PASS и остальных проверок мерж ждёт одобрения владельца
   для HEAD PR. `human.pr = false`: КМ выполняет допуск и мерж после PASS и остальных проверок.
   `human.protected = true` (умолчание): изменение гейтов требует отдельного одобрения владельца.
   `human.protected = false`: КМ пропускает только изменения из списка `gates`, прочие отклоняет.
   Читайте флаг через `Policy.WaitsForTheHuman(policy.FlagPR)` и `…(policy.FlagProtected)`, не по
   карте `Human`. В диспетчер попадает `dispatch.Exception`: `AutoMerge` — это `human.pr`
   выключенный, `AutoGates` — `human.protected` выключенный; нулевые значения означают «ждать
   человека». Без политики (установка M1, `Config.Exception == nil`) всё как в M1: мерж после PASS
   без одобрения, изменение гейта — удержание «изменение гейтов — решение владельца: …».
2. **Ключ `gates`.** Список путей внутри гейтов (`policy.Protected`: `Makefile`, `.github/`,
   `AGENTS.md`, `.kilo/`, `docs/spec.md`, `docs/changes/`, `docs/design/`), которые КМ пропускает
   сам при `human.protected = false`. Путь относительный, без концевой косой черты, каждый один
   раз; путь вне гейтов — `ErrInvalid` с подсказкой, что остальные пути разрешает ключ `paths`.
   Ключа нет — не пропускается ничего. При `human.protected = true` ключ не действует: любое
   изменение гейтов ждёт одобрения. Неперечисленное изменение при выключенном флаге КМ отклоняет:
   попытка завершается без успеха (`unsuccessful`), метка и обращение не создаются, в причине
   стоит источник решения — `решение КМ: human.protected = false (политика <версия>)`. Файл вне
   разрешённых путей (`paths`) — по-прежнему удержание в `reviewed` при любом флаге.
3. **Как идёт ожидание одобрения.** Шаг мержа (`mergePull`) читает PR, затем допуск, затем
   `approvalWaiting`: сначала `protected` (если `Decision.Gates` не пуст), затем `pr` (если нет
   стоящего одобрения этого HEAD). Обращение спрашивается, только когда помимо него ничего не
   удерживает (`Decision.besideTheGates`): иначе `mergeHeld` перечисляет все причины, и владелец
   не получает вопроса, который изменится. Переход как у исключения: метка → обращение → стадия
   `needs-human`; `Merge` в `needs-human` возвращает сохранённое состояние — ожидание ведёт
   `Step` (`waited` → `waitedApproval`). Обращение: объект `PR #N`, версия — HEAD попытки,
   обсуждение — ссылка на PR, поэтому ответ читается в обсуждении PR, а не issue. Причина и вопрос
   детерминированы: номер PR, HEAD, версия политики и отсортированные имена файлов гейтов; ничего
   от «сейчас» и от состояния CI. Повторный шаг находит то же открытое обращение.
4. **Ответы и изменения во время ожидания.** `approve`: метка снимается, запись `Decided` возвращает
    попытку в `reviewed`, и следующий шаг мержа повторяет допуск (`notice.Recheck` сверяет HEAD и
    версию политики — правило 003; одобрение иной версии политики снимается, и шаг мержа спрашивает
    заново под действующей. Пока ответа нет, открытое обращение при иной версии политики переиздаёт
    `reissue` — #173, [notice-after-policy-change](notice-after-policy-change.md)) перед
    запросом. `reject`: попытка завершается без успеха — «<причина
   обращения>; прекращено по решению <автор> (<ссылка>)», PR остаётся открытым. Новый коммит PR,
   пока вопрос открыт: обращение закрывается, метка снимается, проверки нового коммита
   начинаются заново (`newCycle`) — одобрение старого HEAD ничего не разрешает. PR слит руками:
   вопрос снимается, попытка возвращается в `reviewed`, где шаг мержа подтверждает результат.
   Флаг выключили, пока попытка ждёт: обращение отзывается, причина называет «решение КМ:
   human.<флаг> = false», а шаг мержа судит уже по правилу политики. Отозванное решение
   (`Recheck`) возвращает попытку в `reviewed`, где спрашивается заново. Отказы ответа — как у
   исключения (`RefuseAnswer`, карточка показывает «Ответ не принят»).
5. **Свидетельство вердикта: что связывает PASS с вызовом reviewer.** Роли КМ пишут под учётной
   записью владельца ТП ([human-decision-answer-format](human-decision-answer-format.md),
   пункт 10), поэтому автор комментария ничего не доказывает. Вердикт засчитывается, только если
   в базе есть цепочка: комментарий в обсуждении **PR, сохранённого за попыткой** (`pull_requests`
   по `attempt_id`) → запись `reviews` с SHA, номером PR, `call_id` и ссылкой на комментарий →
   вызов из `calls` **этой** попытки (`call.AttemptID`), роли `reviewer`, в состоянии
   «остановлен». Незаписанный комментарий допуск сверяет сам (`confirmComment`): автор —
   настроенная учётная запись reviewer; HEAD в блоке вердикта равен текущему HEAD PR; комментарий
   создан внутри интервала остановленного вызова reviewer этой попытки (от начала вызова,
   округлённого до секунды, до времени подтверждённой остановки); вывод вызова, если он читается и
   содержит вердикт, согласуется с комментарием. Отсюда матрица подмены — ни один случай не даёт
   допуска (`TestAPassIsCountedOnlyFromTheCallOfTheReviewerOfTheAttemptOnTheCommit`): комментарий
   с текстом PASS во время вызова developer этой попытки; во время вызова reviewer другой
   попытки; сохранённый PASS, указывающий на вызов другой попытки («PASS на … принадлежит вызову N
   попытки M, а не попытке K»); PASS на другом SHA; комментарий вне интервалов вызовов. «Другой
   PR» закрыт тем, что обсуждение читается только у PR, сохранённого за попыткой, а `reviews`
   хранит номер PR этого сохранения. Схема базы не менялась: свидетельство — существующие записи
   `reviews`, `calls`, `pull_requests`.
6. **Остаточные ограничения механизма.** (а) Комментарий от учётной записи reviewer, написанный
   **внутри** интервала вызова reviewer этой попытки, принимается за его вердикт, даже если его
   написала роль другой задачи, работающая в это же время под той же учётной записью, — если
   вывод вызова не читается (контейнерный режим, `call.Output` вне хоста) или не содержит вердикта.
   Вывод с вердиктом другого вида или другого SHA подмену ловит. Это ограничение владелец принял
   2026-12-17 как остаточный риск первой версии (issue #63,
   https://github.com/MinistrBob/kilo-man/issues/63#issuecomment-7810139484 ); закрывает его
   отдельная учётная запись reviewer — M5-04 (#83). (б) Ссылка на комментарий в
   выводе вызова только подкрепляет: вывод без ссылки или со ссылкой на другой комментарий ничего
   не опровергает — вердикт выбирается из обсуждения PR
   ([call-output-verdict](call-output-verdict.md)). (в) У допуска нет запаса на часы: комментарий на секунду
   позже времени остановки не подтверждается — безопасная сторона, но на отстающих часах GitHub
   действительный вердикт придётся подтверждать шагом диспетчера, у которого есть `callMargin`
   только для ответов владельца. (г) Проверка `call.AttemptID` — защита в глубину: чужую запись в
   `reviews` может создать только сам КМ, база — граница доверия. (д) Проверяется учётная запись,
   а не человек: владелец, пишущий от имени `reviewer`, неотличим от роли.
7. **Новый HEAD запускает проверки заново.** Если HEAD PR отличается от SHA попытки, шаг мержа
   не удерживает, а начинает новый цикл (`waiting-pr-ci` на новом HEAD). Старые свидетельства на
   новом HEAD не действуют: PASS и исход замечания должны быть названы на новом коммите
   (`verdict`, `remarkOutcomes`), одобрение владельца привязано к HEAD и отзывается (`Recheck`).
    Смена базы — удержание «база продвинулась, нужна интеграция и новые проверки»: принятие базы
    без интеграции не допускается (решение владельца 2026-12-18,
    https://github.com/MinistrBob/kilo-man/issues/65#issuecomment-7837398633 ; запись в журнале
    изменений — 002, применяется координатором).
    Ветку задачи обновляет КМ: исполнитель сливает рабочую ветку в ветку задачи (`git merge`) и
    отправляет её, новый HEAD идёт новым циклом — CI и новое ревью, после PASS КМ сам запрашивает
    мерж; упавшая проверка или FAIL нового ревью ведёт к доработке. При `agent.branch_autoupdate =
    true` (выключен по умолчанию) КМ делает это сам; при выключенном ключе он спрашивает владельца
    обращением вида `base-moved` («Обновить ветку?»): «обновить» — тот же путь, «отклонить» —
    попытка без успеха. Конфликт слияния КМ не разгадывает: слияние откатывается, задача ждёт
    человека с причиной. В контейнерном режиме рабочая копия задачи координатору недоступна:
    КМ обновить ветку не может и сразу зовёт человека, а ветка, обновлённая вручную, идёт новым
    циклом сама. Правка критериев (тело issue) после одобрения тоже удерживает: КМ спрашивает
    владельца обращением `criteria-edited` (решение владельца 2026-12-17, issue #63,
    https://github.com/MinistrBob/kilo-man/issues/63#issuecomment-7810139484 ). Подробности —
    [service-leading-the-task](service-leading-the-task.md).
8. **Источник CI.** Допуск судит по наблюдению адаптера для каждой обязательной проверки
   (источник + имя + приложение), а не по имени: проверка приложения из политики не засчитывается
   по одноимённому заданию Actions — в причине «GitGuardian: отсутствует»
   (`TestAdmitCountsTheCheckOfAnApplicationOnlyFromItsObservation`,
   [app-checks-vs-actions-check-runs](app-checks-vs-actions-check-runs.md)).
9. **Прод-действия исключены до M6-03.** У адаптера нет метода и пути для тега, релиза или записи
   ссылки; тест закрепляет точный список методов `*github.Client` — новая возможность обращений к
   GitHub попадает в него осознанно (`TestTheAdapterHasNoWayToTagOrToRelease`). Мерж идёт только
   в рабочую ветку: PR с другой базой удержан, запрос мержа несёт только ожидаемый HEAD и метод,
   правила ветки не обходятся. CLI-тест записывает все запросы за поток «одобрение → мерж»: кроме
   чтений — только метка, её снятие и один `PUT …/pulls/N/merge`
   (`TestRegisteredProjectMergesAfterTheApprovalAndTouchesNoProductionPath`).
10. **Панель.** Открытое обращение любого вида показывается в «Вопрос владельцу» со ссылкой на
    обсуждение (для `pr`/`protected` — PR). Для попытки без успеха источник — отказ владельца в
    одобрении (`reject`), а при решении КМ — тот флаг, который назван в причине
    (`dispatch.CoordinatorDecision`), а не всегда `human.exception`.
11. **Грабли тестов.** `fixture.withPolicy(human)` ставит `AutoMerge: true` — тесты исключения
    доходят до мержа без обращения; для ожидания одобрения берите `approvalPolicy(autoMerge,
    autoGates, gates…)`. На новом HEAD PASS должен назвать исход замечания на этом HEAD
    (`fixedOnC`), иначе мерж удержан по свидетельству раньше, чем спрашивается одобрение. Ответ
    владельца ставьте на `laterThanEveryCall(f)`, а в CLI-тестах — не раньше чем через минуту
    (`callMargin`) после окончания вызова. Повторяйте `writes()` после сброса `remote.paths`:
    сервер один на оба случая, и `merged` из первого случая приходится сбрасывать.
12. **Переименование судится по двум именам.** Адаптер отдаёт каждый файл с прежним именем
    (`github.File`: `Path` и `PreviousPath` из `previous_filename` ответа GitHub). Допуск судит
    оба имени — `touched` — и в гейтах, и в разрешённых путях: переименование из гейта
    (`AGENTS.md → cmd/kilo-man/AGENTS.md`) — изменение гейта по правилу `protected`, в гейт —
    тоже; переименование из пути вне `paths` в разрешённый — удержание «файлы вне разрешённых
    путей: <прежний путь>»; внутри `paths` между обычными файлами — не мешает. В причине и в
    `Decision.Gates` / `Refused` переименование пишется как «прежний → новый» (`named`), и один
    файл попадает в список один раз, даже если оба имени лежат в гейтах. До первого круга ревью
    PR #110 судилось только новое имя: переименование файла гейта в разрешённый путь проходило
    допуск чисто.
13. **Рабочая и релизная ветки различаются.** Политика, в которой `branches.working` и
    `branches.release` называют одну ветку, недействительна — `ErrInvalid` с путём и причиной.
    Сравнение идёт по имени без удалённого хранилища (`branchName`, как `prBranch` в `main.go`):
    `origin/develop` и `develop` — одна ветка. Иначе ошибка в политике превращала бы рабочий мерж
    в мерж в релизную ветку, а мерж в релизную ветку шагу допуска не принадлежит (PR с базой
    `main` удержан, пункт 9).

Проверки: `policy/policy_test.go` (`TestLoadReadsTheFlagsOfTheMergeAndTheGates`,
`TestLoadRefusesWhatCannotBeUsed` — случаи `gates`), `dispatch/approval_test.go`
(`TestMergeWaitsForTheApprovalOfTheOwnerByTheFlagHumanPR`,
`TestTheRefusalOfTheMergeEndsTheAttemptWithoutSuccess`,
`TestTheFlagHumanPROffLetsTheCoordinatorMergeAfterTheChecks`,
`TestTheFlagTurnedOffWhileTheAttemptWaitedEndsTheWaitToTheCoordinator`,
`TestTheWaitForTheApprovalSurvivesTheRestart`, `TestAnApprovalOfAnotherCommitGivesNoAdmission`,
`TestAnApprovalDoesNotCoverChangedCriteria`, `TestTheEvidenceOfTheFormerCommitDoesNotCoverTheNewOne`,
`TestMergeWaitsForASeparateApprovalOfTheGatesByTheFlagHumanProtected`,
`TestTheFlagHumanProtectedOffLetsTheCoordinatorDecideByTheList`,
`TestMergeStartsTheChecksAnewWhenTheHeadMovedAfterTheReview`,
`TestTheWaitForTheMergeApprovalSurvivesTheChangeOfThePolicy`), `dispatch/admit_gates_test.go`
(`TestAdmitJudgesTheGatesByThePolicyOfTheProject`,
`TestAdmitCountsTheCheckOfAnApplicationOnlyFromItsObservation`,
`TestAPassIsCountedOnlyFromTheCallOfTheReviewerOfTheAttemptOnTheCommit`,
`TestARenamedFileIsJudgedByBothNames`), `github/files_test.go` (`TestPullRequestFiles` — случаи
renamed и removed), `github/production_test.go`
(`TestTheAdapterHasNoWayToTagOrToRelease`), `cmd/kilo-man/merge_policy_test.go`
(`TestRegisteredProjectMergesAfterTheApprovalAndTouchesNoProductionPath`, включая случай
«a renamed gate file waits for the approval»), `cmd/kilo-man/exception_test.go`
(`TestExceptionOfThePolicy`), `web/approval_test.go`
(`TestCardShowsTheWaitForAnApprovalOfTheMergeAndWhoEndedIt`); совпадение веток — случаи
«the working branch is the release branch» в `TestLoadRefusesWhatCannotBeUsed`.
