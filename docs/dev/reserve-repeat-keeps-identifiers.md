# Повтор резервирования не захватывает слот, а без ключей политики выдача отказывает

Компоненты и пути: Очередь ТП — `cmd/kilo-man/internal/queue/reserve.go` (`Reserve`, `active`);
хранилище — `cmd/kilo-man/internal/store/store.go` (`Reserve`, `ErrAttemptActive`, `TakeSlot`),
`store/project.go` (`ProjectByName`); политика — `cmd/kilo-man/internal/policy/policy.go`
(`initiatorsOf`, `specOf`, `LoadRegistered`); адаптер — `cmd/kilo-man/internal/github/issue.go`
(`Issue.State`, `Issue.Author`); CLI — `cmd/kilo-man/main.go` (`runReserve`, `reserveUsage`);
тесты `queue/reserve_test.go`, `main_test.go` (`TestReserve`).

## Что случилось

При выполнении issue #59 команда `reserve` и будущий фоновый опрос (M2-06) получили одну
операцию — `queue.Reserve`. Два места в ней не видны из кода хранилища:

1. `Store.Reserve` при повторе отвечает `ErrAttemptActive` с пустой `Reservation`: прежние
   идентификаторы задачи и попытки хранилище не возвращает. Их читает операция после отказа
   (`active`), и слот она тоже только читает.
2. Параметры проверки ТЗ у `connect` — аргументы `--repo`, `--path`, `--ref`, `--accepted`. У
   зарегистрированного ТП их брать неоткуда, поэтому в политике появились два необязательных
   ключа: `initiators` (учётные записи GitHub) и `spec` (`repo`, `path`, `ref`, `accepted`).

## Как распознать

- `reserve` отвечает «политика … не называет принятую редакцию ТЗ (ключ spec)» или «… не
  называет доверенных инициаторов (ключ initiators)»: перед вами политика вида M2-01 без этих
  ключей. Команды M1 (`dispatch`, `admit`, `merge`) с ней работают, выдача — нет.
- Повтор отвечает `"slot": null, "repeated": true` с кодом 0: попытка освободила слот на время
  ожидания CI. Это не отказ и не повод вызвать `TakeSlot`.
- Тест «гонка команды с сервисом» на одном `*store.Store` ничего не доказывает: соединение одно,
  сериализации двух процессов нет. Каждый вызывающий открывает базу сам (`race` в
  `queue/reserve_test.go`).

## Как правильно

1. Команда и фоновый опрос вызывают `queue.Reserve`, а не `store.Reserve` напрямую: проверки
   входа и возврат прежних идентификаторов живут в операции.
2. При `ErrAttemptActive` прочитать задачу, попытку и слот и вернуть их с `Repeated`; слот не
   брать. Обход «нет слота — вызвать `TakeSlot`» ломает критерий «повтор показывает отсутствие
   слота без захвата» и отбирает слот у следующей задачи (проверено мутацией в #59: падают
   `TestReserveRepeatedAfterTheSlotWasReleasedShowsNoSlot` и случай «repeat after the slot was
   released» в `TestReserve`).
3. Политика без `initiators` и `spec` остаётся действительной: неизвестный ключ политика
   отвергает, а отсутствующий необязательный — нет. Не делайте эти ключи обязательными, пока
   есть установки M2-01: иначе обновление заблокирует ручные команды.
