package runner

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// CoordinatorTokenEnv names the variable with the token of the coordinator for the GitHub API.
// It never reaches the processes of the roles, in either mode: the agents have no credentials
// of the coordinator.
const CoordinatorTokenEnv = "KILO_MAN_GITHUB_TOKEN"

// ReadEnv reads the environment file of the executor in the form Docker accepts for --env-file:
// one KEY=VALUE per line, empty lines and lines that start with # are skipped, nothing is
// unquoted or expanded. The values are the credentials of the role and never reach the logs.
// The token of the coordinator is not a credential of the role: a line with it is refused.
func ReadEnv(r io.Reader) ([]string, error) {
	var env []string
	lines := bufio.NewScanner(r)
	for number := 1; lines.Scan(); number++ {
		line := strings.TrimRight(lines.Text(), "\r")
		key, _, found := strings.Cut(line, "=")
		switch {
		case line == "" || strings.HasPrefix(line, "#"):
			// a blank line or a comment
		case !found || key == "":
			return nil, fmt.Errorf("строка %d: ожидалась запись KEY=VALUE", number)
		case key == CoordinatorTokenEnv:
			return nil, fmt.Errorf("строка %d: %s не передаётся ролям — это токен координатора, а не учётные данные роли",
				number, CoordinatorTokenEnv)
		default:
			env = append(env, line)
		}
	}
	if err := lines.Err(); err != nil {
		return nil, fmt.Errorf("чтение файла окружения: %w", err)
	}
	return env, nil
}
