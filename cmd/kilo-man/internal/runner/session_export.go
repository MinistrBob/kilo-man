package runner

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// ExportSession asks the executor of the export for the session of the call through the container
// of the export and returns the document it answered. The container kilo-man-session-<id> is made
// from the record of the call — its number, mark and attempt are its labels —, from the image, the
// user, the network and the mounts of the containers of the calls and from the command of the
// executor with --sessions-only; it gets no environment of the role and takes no call. The
// container is created and started, its executor is awaited within the readiness wait, the session
// is asked within SessionTimeout, and the container is stopped, inspected and removed whatever
// came of the request. It takes no slot and touches no container of a call: it is told from them
// by its name. session is the number of the session to read and request is the body of the ask —
// what the header takes from the same record of the call —, with summary and save.
//
// When Docker refuses the name as taken, the container under it is inspected by the name: one of
// this call that does not run — the export of a former command, whose executor ended by itself —
// is removed and the creation is repeated once; one that runs is the export of a command still at
// work, and one with another or no label kilo-man.call is not ours. Both are left alone and the
// name is refused with the cause. The stop is confirmed by the inspection alone (halt); the result
// of the request stands whatever became of the container, and warnings name for stderr what stayed
// in Docker: a container not confirmed stopped — it stays until its executor ends by itself —, or
// one stopped but not removed. An error means no document was obtained; its cause is Docker, the
// readiness or the executor of the export.
func ExportSession(ctx context.Context, containers Containers, executor ExecutorSpec, call store.Call,
	session string, request SessionRequest) (agentsession.Document, []string, error) {
	if containers == nil || executor.Image == "" || executor.Network == "" {
		return agentsession.Document{}, nil, fmt.Errorf("%w: контейнерный режим требует границу контейнера, образ и сеть исполнителя", ErrInvalid)
	}
	e := &exporter{containers: containers, executor: executor, address: ExportAddress, pace: containerPace}
	return e.export(ctx, call, session, request)
}

// exporter runs the container of the export of a call for one request of a session. The command of
// the export brings the boundary of the containers, the settings of the executor and the pace of
// the deployed coordinator; a test shortens the pace and serves the executor from its own address.
type exporter struct {
	containers Containers
	executor   ExecutorSpec
	address    func(callID int64) string // address of the executor of the export
	pace       pace
}

// export is ExportSession: the container of the export is created, the session is asked of its
// executor, and the container is stopped, inspected and removed — whatever came of the ask.
func (e *exporter) export(ctx context.Context, call store.Call, session string, request SessionRequest) (
	agentsession.Document, []string, error) {
	name := SessionContainerName(call.ID)
	if err := e.create(ctx, call); err != nil {
		return agentsession.Document{}, nil, fmt.Errorf("контейнер выгрузки не создан: %w", err)
	}
	document, err := e.ask(ctx, call.ID, session, request)
	// Whatever came of the request, the container goes now, and only its inspection tells that it
	// stopped: a container whose stop is not confirmed is left as it is.
	var warnings []string
	if confirmed, verdict := halt(ctx, e.containers, e.pace, name, call.ID, "выгрузки"); confirmed {
		if removeErr := e.containers.Remove(ctx, name); removeErr != nil && !errors.Is(removeErr, ErrContainerMissing) {
			warnings = append(warnings, "контейнер "+name+" не удалён: "+removeErr.Error())
		}
	} else {
		warnings = append(warnings, "контейнер "+name+" не остановлен: "+verdict)
	}
	return document, warnings, err
}

// create makes the container of the export. When Docker refuses its name as taken, the container
// under the name is set free when it is ours to remove (free), and the creation is repeated once.
func (e *exporter) create(ctx context.Context, call store.Call) error {
	spec := exportContainer(call, e.executor)
	for attempt := 1; ; attempt++ {
		_, err := e.containers.Create(ctx, spec)
		if err == nil || !errors.Is(err, ErrNameTaken) || attempt == 2 {
			return err
		}
		if err := e.free(ctx, call.ID); err != nil {
			return err
		}
	}
}

// free makes the name of the container of the export free for a new container after Docker
// refused it as taken. Only a container of this call — by its label kilo-man.call — that does not
// run is removed: the export of a former command, whose executor ended by itself. A container of
// this call that runs is the export of a command still at work, and a container with another or
// no label is not ours: both are left alone and the refusal names the cause. A container Docker
// no longer has leaves the name free.
func (e *exporter) free(ctx context.Context, callID int64) error {
	name := SessionContainerName(callID)
	state, err := e.containers.Inspect(ctx, name)
	switch {
	case errors.Is(err, ErrContainerMissing):
		return nil // the container under the name is gone already: the name is free
	case err != nil:
		return fmt.Errorf("%w %s: осмотр не удался: %w; контейнер не тронут", ErrNameTaken, name, err)
	case state.Call != strconv.FormatInt(callID, 10):
		return fmt.Errorf("%w %s: %s; контейнер не тронут", ErrNameTaken, name, foreignContainer(name, state.Call))
	case state.Running:
		return fmt.Errorf("%w %s: работает выгрузка прежней команды — она завершится сама не позже чем "+
			"через 10 минут после конца последнего запроса; контейнер не тронут", ErrNameTaken, name)
	}
	if err := e.containers.Remove(ctx, name); err != nil && !errors.Is(err, ErrContainerMissing) {
		return fmt.Errorf("%w %s: не работающий контейнер с меткой вызова не удалён: %w", ErrNameTaken, name, err)
	}
	return nil
}

// foreignContainer names a container under the name of the export of a call that carries another
// number in kilo-man.call than the call — or no label at all, which counts as another one.
func foreignContainer(name, label string) string {
	if label == "" {
		return "контейнер " + name + " без метки " + LabelCall
	}
	return "контейнер " + name + " помечен " + LabelCall + "=" + label + " вместо номера вызова"
}

// exportContainer is the container of the export of the call: the labels of the record of the call
// and, of the executor, the image, the user, the network and the mounts alone. The environment of
// the role never comes: a plain executor that takes the start of a role must not appear in the
// network with the credentials of a task. The mounts are those of the containers of the calls, the
// data of the agent among them: the export reads the session there.
func exportContainer(call store.Call, executor ExecutorSpec) ContainerSpec {
	return ContainerSpec{
		Executor: ExecutorSpec{Image: executor.Image, User: executor.User, Network: executor.Network, Binds: executor.Binds},
		Call:     call.ID,
		Mark:     call.Mark,
		Attempt:  call.AttemptID,
		Export:   true,
	}
}

// ask starts the container of the export, waits for its executor within the readiness wait — the
// question of the call is answered with 404 there — and asks it for the session within
// SessionTimeout. Whatever fails comes back with its cause; the caller stops the container.
func (e *exporter) ask(ctx context.Context, callID int64, session string, request SessionRequest) (
	agentsession.Document, error) {
	name := SessionContainerName(callID)
	if err := e.containers.Start(ctx, name); err != nil {
		return agentsession.Document{}, fmt.Errorf("контейнер выгрузки не запущен: %w", err)
	}
	executor := NewExecutorClient(e.address(callID), e.pace.request)
	lead := "исполнитель выгрузки в контейнере " + name
	if _, err := awaitReady(ctx, executor, callID, e.pace); err != nil {
		return agentsession.Document{}, fmt.Errorf("%s не ответил за %s: %w", lead, e.pace.ready, err)
	}
	document, err := executor.Session(ctx, session, request)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		// The request of the session ran out of its own deadline; the coordinator was not stopped.
		err = fmt.Errorf("%s не уложился в %s: %w", lead, SessionTimeout, err)
	}
	return document, err
}
