package runner

import (
	"strings"
	"testing"
)

func TestReadEnvKeepsValuesAsTheyAre(t *testing.T) {
	content := "# учётные данные роли\nGITHUB_TOKEN=secret-example\n\nEMPTY=\r\nKILO_MAN_VALUE=\"quoted = sign\"\r\n" +
		"SPACED= kept as is \n"
	env, err := ReadEnv(strings.NewReader(content))
	want := []string{"GITHUB_TOKEN=secret-example", "EMPTY=", `KILO_MAN_VALUE="quoted = sign"`, "SPACED= kept as is "}
	if err != nil || strings.Join(env, "|") != strings.Join(want, "|") {
		t.Errorf("ReadEnv() = %q, %v; want %q", env, err, want)
	}
	for _, tc := range []struct{ name, content, want string }{
		{"no equals sign", "A=1\nBROKEN\n", "строка 2"},
		{"empty key", "=value\n", "строка 1"},
		{"coordinator token", "GH_TOKEN=role\nKILO_MAN_GITHUB_TOKEN=coordinator\n",
			"строка 2: KILO_MAN_GITHUB_TOKEN не передаётся ролям"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ReadEnv(strings.NewReader(tc.content)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("ReadEnv(%q) error = %v; want ошибка с %q", tc.content, err, tc.want)
			}
		})
	}
}
