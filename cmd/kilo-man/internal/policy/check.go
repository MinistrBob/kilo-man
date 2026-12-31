package policy

import (
	"fmt"
	"os"
)

// The checks of the content of a file of the settings before the panel of the owner writes it
// (record 006, section 5, point 4): the code that reads the files when the program acts — Load,
// LoadRegistered and readDefaults —, over the content instead of the file at the path, so that a
// refusal names the file the owner is about to replace and comes before anything is written. The
// panel is the only writer: the commands and the services keep reading the files by Load,
// LoadRegistered and LoadDefaults.

// Registered is a project registered in the database as the checks need it: the name it is
// registered under and the path of the file of its policy — store.Project carries both.
type Registered struct {
	Name string
	Path string
}

// CheckPolicy checks the content as the policy of the project registered under the name at path,
// with the file of the defaults of the installation next to the database at db as it stands: by the
// rules Load and LoadRegistered read the file by, with the same errors — a file of the defaults
// that cannot be read, a policy that cannot be used as it is written, or one that names another
// repository than the registered one. The errors name the path, whoever's content is checked.
func CheckPolicy(db, path, name string, content []byte) error {
	def, err := readDefaults(DefaultsPath(db))
	if err != nil {
		return err
	}
	return checkPolicy(path, name, content, def)
}

// CheckDefaults checks the content as the file of the defaults of the installation at path: by the
// rules of that file, and with the policy of every registered project as the service checks them
// at its start (record 006, section 5, point 4; П1). A policy that is valid with the file of the
// defaults as it stands has to stay valid with the content; the first one that would not is the
// error BreaksPolicy, naming the project and what Load gives for its policy with the content. A
// policy that is invalid today blocks nothing, even when the content adds a second cause to it
// (П15): the panel mends the file, and the policy is corrected by its own saving.
func CheckDefaults(db, path string, content []byte, registered []Registered) error {
	_, set, err := readSettings(content, settingKeys)
	if err != nil {
		return fmt.Errorf("умолчания %s: %w: %v", path, ErrDefaultsInvalid, err)
	}
	// A policy is valid today when LoadRegistered reads it with the file of the defaults as it
	// stands. With a file that cannot be read today none is, and nothing blocks the saving.
	today, err := readDefaults(DefaultsPath(db))
	if err != nil {
		return nil
	}
	def := defaults{Path: path, Version: versionOf(content), settings: set}
	for _, project := range registered {
		policy, err := os.ReadFile(project.Path)
		if err != nil {
			continue
		}
		if err := checkPolicy(project.Path, project.Name, policy, today); err != nil {
			continue
		}
		if err := checkPolicy(project.Path, project.Name, policy, def); err != nil {
			return &BreaksPolicy{Name: project.Name, Path: project.Path, Err: err}
		}
	}
	return nil
}

// BreaksPolicy is the refusal of a content for the file of the defaults: the policy of the project
// Name at Path, valid with the file as it stands, would be invalid with the content. Err is what
// Load gives for the policy with the content — it names the path of the policy.
type BreaksPolicy struct {
	Name string
	Path string
	Err  error
}

func (e *BreaksPolicy) Error() string {
	return fmt.Sprintf("ТП %s: %v", e.Name, e.Err)
}

func (e *BreaksPolicy) Unwrap() error {
	return e.Err
}

// checkPolicy is Load and LoadRegistered over the content instead of the file at path: the policy
// is read with the defaults def and has to name the repository registered under the name. The
// version is not set: the caller of a check needs no policy.
func checkPolicy(path, name string, content []byte, def defaults) error {
	loaded, err := parse(path, content, def)
	if err != nil {
		return fmt.Errorf("политика %s: %w: %v", path, ErrInvalid, err)
	}
	return namesRepository(loaded, name)
}
