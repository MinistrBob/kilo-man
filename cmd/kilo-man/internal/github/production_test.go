package github

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// TestTheAdapterHasNoWayToTagOrToRelease covers the eighth criterion of the admission of the
// merge at the adapter: until the release goes by a decision of the owner (M6-03, M6-04), the
// coordinator must have no way to start the deployment to production from its own actions — a
// tag, a release or a written reference. The client has exactly the exported methods listed
// here — a new one is a new capability towards GitHub and belongs in this list on purpose —,
// none of them is about a tag or a release, and no source of the package asks GitHub for a path
// of the references, the tags or the releases. The merge and the closing of an issue as
// completed are the only writes the dispatcher leads to: the request of the merge carries the
// expected HEAD and the method alone (merge_test), and the request of the closing carries the
// closed state with the reason completed alone (close_test). PullRequestCommits reads the
// messages of the commits of a pull request for the references that would close an issue at
// the merge; it writes nothing. PullRequestState and IssueState read the state of one pull
// request and of one issue with a request each — what every step of the dispatcher asks first,
// to end an attempt whose pull request or issue was closed outside the service —; they write
// nothing. Compare reads how a branch stands towards the commit of a merge — whether the result
// of a task merged outside the service still stands in the working branch —; it writes nothing.
func TestTheAdapterHasNoWayToTagOrToRelease(t *testing.T) {
	allowed := []string{"AddLabels", "BlockedBy", "BranchHead", "CloseIssue", "Comments", "Compare", "Issue",
		"IssueEvents", "IssueLabels", "IssueState", "LabeledIssues", "Merge", "PullRequest", "PullRequestByHead",
		"PullRequestCommits", "PullRequestFiles", "PullRequestState", "RemoveLabels", "RequiredChecks", "WithToken"}
	typ := reflect.TypeOf(&Client{})
	var methods []string
	for i := 0; i < typ.NumMethod(); i++ {
		method := typ.Method(i).Name
		methods = append(methods, method)
		if regexp.MustCompile(`(?i)tag|release`).MatchString(method) {
			t.Errorf("метод %s адаптера похож на действие с тегом или релизом; want до M6-03 никаких", method)
		}
	}
	if !reflect.DeepEqual(methods, allowed) {
		t.Errorf("методы адаптера = %q; want ровно %q: новая возможность обращений к GitHub попадает сюда осознанно",
			methods, allowed)
	}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		read++
		for _, path := range []string{`"/git/`, `"/releases`, `"/tags`, `git/refs`, `git/tags`} {
			if strings.Contains(string(src), path) {
				t.Errorf("%s обращается к GitHub по пути %q; want до M6-03 никаких записей ссылок, тегов и релизов", name, path)
			}
		}
	}
	if read == 0 {
		t.Errorf("исходников пакета прочитано %d; want хотя бы один: проверка путей не должна молчать", read)
	}
}
