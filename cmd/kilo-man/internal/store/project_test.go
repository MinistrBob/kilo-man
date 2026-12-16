package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisteredProjectIsFoundByItsRepositoryAndKeepsItsIdentifier(t *testing.T) {
	st, _ := open(t)
	ctx := context.Background()
	if projects, err := st.Projects(ctx); err != nil || len(projects) != 0 {
		t.Errorf("Projects() новой базы = %+v, %v; want ни одного проекта", projects, err)
	}
	if _, err := st.Project(ctx, "R_kgDOB"); !errors.Is(err, ErrNotFound) {
		t.Errorf("Project() без регистрации error = %v; want %v", err, ErrNotFound)
	}

	// Регистрация без идентичности репозитория или с относительным путём к политике не пишется.
	for name, project := range map[string]Project{
		"no repository": {RepoID: "", Name: "example/tp", PolicyPath: "/data/km/policy.json"},
		"no name":       {RepoID: "R_kgDOB", Name: " ", PolicyPath: "/data/km/policy.json"},
		"relative path": {RepoID: "R_kgDOB", Name: "example/tp", PolicyPath: "policy.json"},
		"empty path":    {RepoID: "R_kgDOB", Name: "example/tp", PolicyPath: ""},
	} {
		if _, err := st.RegisterProject(ctx, project); !errors.Is(err, ErrInvalid) {
			t.Errorf("RegisterProject(%s) error = %v; want %v", name, err, ErrInvalid)
		}
	}
	if projects, err := st.Projects(ctx); err != nil || len(projects) != 0 {
		t.Errorf("Projects() после отказов = %+v, %v; want ни одного проекта", projects, err)
	}

	first, err := st.RegisterProject(ctx, Project{RepoID: "R_kgDOB", Name: "example/tp",
		PolicyPath: "/data/km/policy/example-tp.json"})
	if err != nil {
		t.Fatalf("RegisterProject() error = %v", err)
	}
	if first.ID != 1 || first.CreatedAt.IsZero() || first.PolicyPath != "/data/km/policy/example-tp.json" {
		t.Errorf("RegisterProject() = %+v; want идентификатор, время и путь к политике", first)
	}
	byID, err := st.Project(ctx, "R_kgDOB")
	if err != nil || byID != first {
		t.Errorf("Project() = %+v, %v; want %+v", byID, err, first)
	}
	projects, err := st.Projects(ctx)
	if err != nil || len(projects) != 1 || projects[0] != first {
		t.Errorf("Projects() = %+v, %v; want %+v", projects, err, first)
	}
	if _, err := st.Project(ctx, ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("Project(\"\") error = %v; want %v", err, ErrInvalid)
	}

	// Поиск по имени — начало выдачи: имя без учёта регистра, неизвестное и пустое имена отказывают.
	byName, err := st.ProjectByName(ctx, "Example/TP")
	if err != nil || byName.ID != first.ID || byName.RepoID != "R_kgDOB" || byName.Name != "example/tp" {
		t.Errorf("ProjectByName() = %+v, %v; want регистрация %d", byName, err, first.ID)
	}
	if _, err := st.ProjectByName(ctx, "example/other"); !errors.Is(err, ErrNotFound) {
		t.Errorf("ProjectByName() без регистрации error = %v; want %v", err, ErrNotFound)
	}
	if _, err := st.ProjectByName(ctx, " "); !errors.Is(err, ErrInvalid) {
		t.Errorf("ProjectByName(\"\") error = %v; want %v", err, ErrInvalid)
	}

	// Повторное подключение того же ТП обновляет путь к политике и держит идентификатор и время.
	again, err := st.RegisterProject(ctx, Project{RepoID: "R_kgDOB", Name: "example/tp",
		PolicyPath: "/data/km/policy/v2.json"})
	if err != nil || again.ID != first.ID || !again.CreatedAt.Equal(first.CreatedAt) ||
		again.PolicyPath != "/data/km/policy/v2.json" {
		t.Errorf("RegisterProject() повторно = %+v, %v; want идентификатор %d с новым путём", again, err, first.ID)
	}

	// Другой репозиторий под занятым именем и то же имя под другим репозиторием не регистрируются.
	if _, err := st.RegisterProject(ctx, Project{RepoID: "R_other", Name: "example/tp",
		PolicyPath: "/data/km/policy/other.json"}); err == nil {
		t.Errorf("RegisterProject() чужого репозитория под занятым именем = nil; want отказ")
	}
	if projects, err = st.Projects(ctx); err != nil || len(projects) != 1 || projects[0].PolicyPath != "/data/km/policy/v2.json" {
		t.Errorf("Projects() после отказа = %+v, %v; want прежний проект", projects, err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	path := filepath.Join(t.TempDir(), "readonly.db")
	writer, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	writer.Close()
	live, err := OpenReadonly(path)
	if err != nil {
		t.Fatalf("OpenReadonly() error = %v", err)
	}
	defer live.Close()
	if _, err := live.RegisterProject(ctx, Project{RepoID: "R_kgDOB", Name: "example/tp",
		PolicyPath: "/data/km/policy.json"}); err == nil || !strings.Contains(err.Error(), "readonly") {
		t.Errorf("RegisterProject() в соединении чтения error = %v; want отказ записи", err)
	}
}
