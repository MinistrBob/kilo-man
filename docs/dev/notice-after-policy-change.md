# Смена политики не делает ожидающее обращение нерешаемым: ответ исполняется, а без ответа обращение переиздаётся под действующей версией

Компоненты и пути: Обращения — `cmd/kilo-man/internal/notice/notice.go` (`Recheck`); Диспетчер —
`cmd/kilo-man/internal/dispatch/exception.go` (`waited`, `unanswered`, `reissue`, `reissuedCause`,
`decided`, поле `Exception.Version`), `approval.go` (`approval`, `approvalWaiting`,
`waitedApproval`, `decidedApproval`), `closing.go` (`waitedClosing`), `admit.go` (`gates`); Состояние —
`cmd/kilo-man/internal/store/notice.go` (`WaitForDecision`, `Decision.PolicyVersion`,
`RevokeDecision`, таблицы `notices`, `decisions`); служба — `cmd/kilo-man/internal/dispatch/service.go`
(перечитывает политику перед раундом). Смежные заметки: [exception-and-limited-retry](exception-and-limited-retry.md),
[human-decision-answer-format](human-decision-answer-format.md), [merge-admission-by-policy](merge-admission-by-policy.md).

## Что случилось

На стенде 26.12.2026 (#173) владелец сменил политику ТП, пока два обращения ждали ответа. Ответ на
обращение, открытое при прежней версии политики, служба приняла и в ту же секунду отозвала
(`notice.Recheck`: «политика изменилась: решение принято по версии …, сейчас …»). Следующий шаг
спросил заново с новой причиной и новым ID, а повторная публикация той же строки отвечала
«идентификатор устарел»: попытки оставались в `needs-human`, строки висели в панели как «ожидание
решения владельца». После любого изменения политики все ожидающие обращения становились нерешаемыми
без второго ответа по новому ID.

## Как распознать

- `decisions.revoked_because` начинается с «политика изменилась», а в причине попытки стоит
  «…; решение отозвано: политика изменилась: …», хотя владелец ответил верной строкой.
- В панели «ожидание решения владельца» не уходит после ответа, а ID обращения в карточке другой,
  чем в строке ответа.
- В тестах: смена `f.config.Exception.Version` + `f.rebuild()` при открытом обращении возвращала
  `Result.Cause` «решение отозвано: политика изменилась».

## Как правильно

1. **Решение отзывает только изменение объекта.** `notice.Recheck(ctx, st, decision, version)`
   перечитывает запись и сверяет версию объекта (HEAD, редакция); параметра версии политики у него
   больше нет. `decisions.policy_version` остаётся в записи как сведения — по какой политике
   владелеца спрашивали. Вопрос владельцу всегда об объекте, и он читается одинаково при любой версии
   политики; принятое изменение 001 говорит то же: «Изменение содержимого или кандидата отменяет
   прежнее одобрение», а «при смене режима ожидающий переход оценивается заново».
2. **Флаг, выключенный во время ожидания, судится правилом политики, а не отзывом решения.**
   `waited` и `waitedApproval` сначала смотрят `human.exception` / `coordinatorDecides(kind)`,
   `waitedClosing` — `AutoClose`: обращение отзывается, и дальше решает координатор. Это порядок
   существовавший, он стоит до чтения обсуждения.
3. **Порядок шага: сначала чтение обсуждения по прежнему обращению, потом переиздание.** Шаг читает
   обсуждение для открытого обращения (`notice.Answer`); найденный ответ исполняется, какое бы
   изменение политики ни случилось. Только если действительного ответа нет (`got.Decision.ID == 0`),
   `unanswered` вызывает `reissue`. Иначе ответ владельца, написанный между сменой политики и
   следующим шагом, отражался бы как устаревший ID.
4. **Переиздание — тот же вопрос под действующей версией.** `reissue` берёт открытое обращение,
   сбрасывает `ID`, `State`, `Refusal`, ставит `PolicyVersion` = `d.config.Exception.Version` и в
   причине заменяет прежнюю версию политики на действующую (в причинах видов `pr`, `protected`,
   `close` она названа в тексте), затем `WaitForDecision`: прежнее обращение закрывается как
   `superseded`, новое получает свой ID и событие доставки. `reissue` ничего не делает для
   неоткрытого обращения и для обращения под действующей версией — вызывать можно без проверки.
5. **Переиздание — не переход.** Стадия и причина попытки не меняются, метка не ставится второй раз,
   записи в журнале нет; `Result.Cause` шага получает «; политика изменилась: обращение N переиздано
   под версией <версия> как обращение M». Отказ (`RefuseAnswer`) на переиздаваемом обращении не
   сохраняется: следующий шаг читает обсуждение уже для нового ID и сохранит отказ на нём.
6. **Ответ по прежнему ID после переиздания отклоняется** («ответ на обращение N, а открыто M:
   идентификатор устарел») — владелец отвечает по ID из карточки панели. Это штатный путь
   `notice.Answer`, а не ошибка.
7. **Описания в `docs/design/` пока описывают прежнее правило.** `automation.md` («изменившиеся
   объект или версия политики отменяют его») и `storage.md` («изменившиеся объект или политика
   отменяют решение с причиной») не менялись: роль developer их не правит; приведение описаний к
   коду — вопрос владельца/архитектора, вынесенный в описание PR задачи #173.
8. **Повторный выпуск issue по метке после завершения без успеха не изменился.** Попытка остаётся
   активной, опрос и `reserve` отвечают «повтор» (изменение 001, M2-08,
   `queue.TestTheLabelDoesNotRestartTheInputStoppedWithoutSuccess`). #173 этого не трогает.
9. **Грабли тестов.** В `dispatch/policy_change_test.go` смена политики — это
   `f.changedPolicy()` (заменяет `Exception.Version` и пересобирает диспетчер); после пересборки
   время ответа владельца берите через `laterThanEveryCall(f)`, а не от `f.clock()`. В тесте службы
   версия политики меняется перезаписью файла политики (`os.WriteFile(project.PolicyPath,
   autoPolicy(content))`); служба перечитывает политику перед раундом, поэтому новая версия
   доходит до диспетчера без пересборки. `s.cfg.Reworks = 1` сокращает путь до исключения до трёх
   раундов (developer → reviewer без вердикта → `needs-human`).

Проверки: `notice/notice_test.go` (`TestRecheckTakesBackTheDecisionOfAnotherVersion`),
`dispatch/policy_change_test.go` (`TestTheAnswerToTheNoticeOfTheFormerPolicyIsExecuted`,
`TestTheNoticeOfTheFormerPolicyIsIssuedAnewUnderThePolicyThatStandsNow`,
`TestTheNoticeOfTheClosingIsIssuedAnewUnderThePolicyThatStandsNow`,
`TestTheApprovalOfTheMergeSurvivesTheChangeOfThePolicy`,
`TestTheServiceExecutesTheAnswerToTheNoticeOfTheFormerPolicy`), `dispatch/admit_gates_test.go`
(`TestAdmitJudgesTheGatesByThePolicyOfTheProject`, случай «human.protected on»).
