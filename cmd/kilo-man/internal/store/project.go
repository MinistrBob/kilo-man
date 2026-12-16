package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// projectSchema is created by migration 1: the trusted registration of the target projects.
// A database of the M1 schema gets the table when the coordinator opens it; a connection for
// reading only reports the database as one of a former schema until then.
const projectSchema = `
CREATE TABLE IF NOT EXISTS projects (
	id          INTEGER PRIMARY KEY,
	repo_id     TEXT NOT NULL UNIQUE,
	name        TEXT NOT NULL UNIQUE,
	policy_path TEXT NOT NULL,
	created_at  TEXT NOT NULL
);
`

// Project is the trusted registration of one target project in the database: the identity of
// its repository in GitHub, its name owner/name and the file of its policy outside the working
// copy of the roles. The tasks of the project carry the same RepoID, so a command finds the
// project of a task by the database alone.
type Project struct {
	ID         int64     `json:"id"`
	RepoID     string    `json:"repo_id"`
	Name       string    `json:"name"`
	PolicyPath string    `json:"policy_path"`
	CreatedAt  time.Time `json:"created_at"`
}

// RegisterProject stores the project or updates the registration of the same repository, as
// a repeated connection of the project does: the former registration keeps its identifier.
// The path of the policy must be absolute, since the commands read the file from any working
// directory.
func (s *Store) RegisterProject(ctx context.Context, project Project) (Project, error) {
	project.Name = strings.TrimSpace(project.Name)
	project.PolicyPath = filepath.Clean(project.PolicyPath)
	if project.RepoID == "" || project.Name == "" || !filepath.IsAbs(project.PolicyPath) {
		return Project{}, fmt.Errorf("%w: регистрация ТП должна называть репозиторий GitHub, имя owner/name и абсолютный путь к политике, получены %q, %q и %q",
			ErrInvalid, project.RepoID, project.Name, project.PolicyPath)
	}
	row := s.db.QueryRowContext(ctx, `INSERT INTO projects (repo_id, name, policy_path, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (repo_id) DO UPDATE SET name = excluded.name, policy_path = excluded.policy_path
		RETURNING id, repo_id, name, policy_path, created_at`,
		project.RepoID, project.Name, project.PolicyPath, formatTime(now()))
	registered, err := scanProject(row)
	if err != nil {
		return Project{}, fmt.Errorf("регистрация ТП %s: %w", project.Name, err)
	}
	return registered, nil
}

// Project returns the registration of the project of the repository, or ErrNotFound when the
// repository is not registered in this database.
func (s *Store) Project(ctx context.Context, repoID string) (Project, error) {
	if repoID == "" {
		return Project{}, fmt.Errorf("%w: идентичность репозитория должна быть заполнена", ErrInvalid)
	}
	project, err := scanProject(s.db.QueryRowContext(ctx,
		`SELECT id, repo_id, name, policy_path, created_at FROM projects WHERE repo_id = ?`, repoID))
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, fmt.Errorf("репозиторий %s: %w", repoID, ErrNotFound)
	}
	return project, err
}

// ProjectByName returns the registration of the project of the name owner/name, or ErrNotFound
// when no project of the database is registered under it. The name ignores the case, as the
// name of a repository of GitHub does.
func (s *Store) ProjectByName(ctx context.Context, name string) (Project, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Project{}, fmt.Errorf("%w: имя ТП должно быть заполнено", ErrInvalid)
	}
	projects, err := s.Projects(ctx)
	if err != nil {
		return Project{}, err
	}
	for _, project := range projects {
		if strings.EqualFold(project.Name, name) {
			return project, nil
		}
	}
	return Project{}, fmt.Errorf("ТП %s не зарегистрирован в этой базе: %w", name, ErrNotFound)
}

// Projects returns every registered project by name; an empty list means the installation
// has no registered project.
func (s *Store) Projects(ctx context.Context) ([]Project, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, repo_id, name, policy_path, created_at FROM projects ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("чтение проектов: %w", err)
	}
	defer rows.Close()
	var projects []Project
	for rows.Next() {
		project, err := scanProject(rows)
		if err != nil {
			return nil, fmt.Errorf("чтение проектов: %w", err)
		}
		projects = append(projects, project)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("чтение проектов: %w", err)
	}
	return projects, nil
}

func scanProject(row scanner) (Project, error) {
	var project Project
	var created string
	err := row.Scan(&project.ID, &project.RepoID, &project.Name, &project.PolicyPath, &created)
	if err != nil {
		return Project{}, err
	}
	project.CreatedAt, err = parseTime(created)
	return project, err
}
