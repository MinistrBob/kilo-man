# Обращение и решение хранят версию умолчаний и свёртку флагов: правка умолчаний заменяет вопрос только при изменении флагов

Компоненты и пути: Обращения — `cmd/kilo-man/internal/notice/notice.go` (`Recheck`); Состояние —
`cmd/kilo-man/internal/store/schema.go` (миграция 8), `cmd/kilo-man/internal/store/notice.go` (`WaitForDecision`,
`ResolveNotice`, `SameFlags`); политика проекта — `cmd/kilo-man/internal/policy/policy.go` (`FlagsVersion`);
диспетчер — `cmd/kilo-man/internal/dispatch/exception.go` (`Exception.FlagsVersion`, `underTheRule`, `reissue`,
`reissuedCause`), `approval.go` (`approval`), `admit.go` (`GateRule.FlagsVersion`), `service.go` (`ExceptionOf`).
Смежные заметки: [notice-after-policy-change](notice-after-policy-change.md),
[human-decision-answer-format](human-decision-answer-format.md), [versioned-migrations](versioned-migrations.md).

## Что случилось

При выполнении issue #123 (M2-18, запись 003, раздел 7).

1. **Порядок аргументов `Recheck`.** Свёртка — последний аргумент:
   `Recheck(ctx, st, decision, policyVersion, version, flagsVersion)`: версия объекта стоит там, где стояла,
   новая величина добавлена в конец. В тестах рука сама ставила свёртку перед версией объекта — причём
   отзыва «объект изменился: … сейчас flags-1»: три строки аргументов-строк подряд не различает глаз.
2. **Форма свёртки зафиксирована тестом.** `Policy.FlagsVersion()` считает SHA-256 записи
   `map[string]map[string]bool{"human": …, "agent": …}` через `encoding/json`: ключи обоих объектов по
   алфавиту, сначала `agent`, потом `human`, каждый флаг `HumanFlags` и `AgentKeys` с действующей величиной.
   `policy_test.go` (`flagsBuiltIn`, `flagsOfA`, `flagsOfB`, `TestFlagsVersionIsTheFoldOfTheEffectiveFlags`)
   сверяет свёртку с буквальной записью. Изменить форму — значит обесценить свёртки в сохранённых обращениях
   и решениях: открытые обращения заменятся, решения снимутся.
3. **Пустая свёртка — запись прежней программы.** `store.SameFlags(stored, flags)` истина, когда свёртки
   равны или когда в записи пусто. Одно правило для трёх мест: `WaitForDecision` (`same`), `Recheck` и
   `underTheRule` диспетчера. Поэтому обновление программы само по себе не заменяет обращения и не снимает
   решения; `WaitForDecision` не требует заполненных `DefaultsVersion` и `FlagsVersion` — иначе тесты не
   смогли бы изображать записи прежней программы.
4. **Переиздание по свёртке.** Открытое обращение с иной свёрткой при той же версии политики переиздаётся
   на шаге без ответа (`unanswered` → `reissue`), как обращение иной версии политики с #173. Без этого
   свёртка в `WaitForDecision` сравнивалась бы только в тестах: диспетчер вызывает его при открытом обращении
   лишь из `reissue`. Причина шага различает два случая (`reissuedCause`): «политика изменилась: обращение N
   переиздано под версией V как обращение M» и «действующие флаги изменились: обращение N переиздано как
   обращение M».
5. **Флаг выключился во время ожидания — раньше переиздания.** `coordinatorDecides(kind)` в
   `waitedApproval`/`waitedClosing` и `!Human` в `waited` стоят до чтения обсуждения: обращение вида `pr`
   при `human.pr = false` из умолчаний отзывается (`backToReview`), а не переиздаётся — владельца не
   спрашивают о том, что КМ решает сам.

## Как распознать

- В `decisions.revoked_because` — «объект изменился: … сейчас <64 hex>»: в `Recheck` версия объекта и
  свёртка поменяны местами.
- После обновления все открытые обращения заменены, а решения сняты причиной о свёртке: свёртка в новых
  записях пустая — вызывающий код передаёт `Exception` без `FlagsVersion` (собранное вручную, а не
  `ExceptionOf`), либо изменилась форма записи свёртки.

## Как правильно

- Величины в обращение передавать из правила: `ExceptionOf` заполняет `Version`, `DefaultsVersion` и
  `FlagsVersion`; конструкторы обращений и `reissue` берут все три из `d.config.Exception`, не из
  прежнего обращения.
- Новую миграцию, добавляющую столбец, писать с проверкой наличия по `pragma_table_info` для каждой пары
  «таблица, столбец» (миграция 8) и обновлять счётчики версий в тестах: `store/{migration,refusal,input,
  retry,step}_test.go`, `main_test.go`.
- Тесты с двумя ТП — на настоящих файлах раздела 4 записи 003 (`dispatch/defaults_change_test.go`):
  файл политики лежит в каталоге без вложенности, лимит слотов `Reserve` — 2, иначе вторая задача не
  резервируется.

Проверки: `store/migration_test.go` (`TestTheVersionsOfTheNoticeAreAddedWhereTheyAreMissing`,
`TestUpdateOfTheM1DatabaseKeepsEveryRecord`), `store/notice_test.go`
(`TestWaitForDecisionReplacesTheOpenNoticeOnlyWhenTheFlagsChange`, `TestResolveNoticeClosesTheNoticeAndKeepsItsDelivery`),
`policy/policy_test.go` (`TestFlagsVersionIsTheFoldOfTheEffectiveFlags`), `notice/notice_test.go`
(`TestRecheckTakesBackTheDecisionOfOtherFlags`), `dispatch/defaults_change_test.go`,
`dispatch/policy_change_test.go` (`TestTheNoticeOfTheFormerFoldIsIssuedAnewUnderTheFlagsThatStandNow`,
`TestTheAnswerToANoticeOfTheFormerFoldIsTakenBackAndTheQuestionIsAskedAnew`), `web/reader_test.go`
(`TestTheDatabaseBeforeTheVersionsOfTheNoticeIsRefusedUntilTheCoordinatorMigrates`).
