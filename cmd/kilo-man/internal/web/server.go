package web

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/policy"
	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// bundleScript, bundleStyle and indexHTML are the bundle of the panel — the application the
// owner's browser runs, built from ui/ (record 008): the one module, its style sheet and the
// embedded document that connects them. They are committed next to the sources of the panel, so
// the build and the tests need no Node. The document is not a file under /assets: the addresses of
// the pages serve it (document), and the application draws the page by the model at the address of
// its JSON. They are the whole of what /assets answers (assets).
//
//go:embed static/main.js
var bundleScript []byte

//go:embed static/main.css
var bundleStyle []byte

//go:embed static/index.html
var indexHTML []byte

// stages are the values of the filter by stage, the queue of the tasks without an attempt first.
// The last two but one count the tasks cancelled and completed by the coordinator outside the
// service apart from the stages the dispatcher stores for them (statusOf).
var stages = []string{Queue, store.StageDeveloping, store.StageWaitingPR, store.StageWaitingPRCI,
	store.StageWaitingReview, store.StageReviewing, store.StageRework, store.StageReviewed,
	store.StageNeedsHuman, store.StageTargetCI, store.StageClosing, store.StageUnsuccessful, StatusCancelled,
	store.StageDone, StatusDoneByCoordinator}

// panel serves the pages and the JSON answers of the models from the reader.
type panel struct {
	reader *Reader
}

// Addresses of the pages outside the projects: the tasks without a project, the settings of
// the program — the latter is served by its own record — and the stub of the new project — the
// page is outside the tree of the navigation, no item of it leads there; the addresses of a
// project are built by projectAddress.
const (
	looseAddress      = "/tasks"
	newProjectAddress = "/projects/new"
	// settingsAddress is the page of the settings of the program; the page of a project is
	// projectAddress(name, "/settings").
	settingsAddress = "/settings"
)

// Handler returns the HTTP handler of the panel. Every page and every JSON answer asks for
// the credentials of the owner first. The addresses of the pages answer the embedded document
// of the application (record 008, section 3): it draws the page by the model at the address of
// the JSON and re-reads it — the pages do not reload themselves.
//
//	GET /                              308 to the tasks of the first project by name — to the
//	                                   tasks without a project when there are any and no project
//	                                   is registered —, or the document: the application draws
//	                                   «Проекты не зарегистрированы» by the tree
//	GET /state.json                    308 to the model of the same set
//	GET /projects/{owner}/{name}/tasks the document; the application draws the overview of the
//	                                   project by …/state.json
//	GET /projects/new                  the document of the stub «Добавление проекта»: the panel
//	                                   creates no project — the command connect registers one
//	GET /tasks                         the document of the tasks without a project
//	GET /tasks/{id}                    the document of the card of the task
//	GET /projects/{owner}/{name}/state.json, /tasks/state.json
//	                                   the model of the overview as JSON
//	GET /tasks/{id}/state.json         the model of the card as JSON
//	GET /api/tree.json                 the model of the tree of the navigation as JSON — the
//	                                   projects with the number of their tasks and the tasks
//	                                   without a project —, for the application of the panel
//	                                   (record 008)
//	GET /projects/{owner}/{name}/settings.json
//	                                   the model of the settings of the project as JSON — its
//	                                   policy (record 006); a project that is not registered is
//	                                   404 by its text
//	GET /projects/{owner}/{name}/settings
//	                                   the document; the application draws the settings of the
//	                                   project by …/settings.json (record 008-5)
//	GET /settings.json                 the model of the settings of the program as JSON — the
//	                                   defaults of the installation and «Окружение стенда»
//	GET /settings                      the document; the application draws the settings of the
//	                                   program by /settings.json
//	POST /projects/{owner}/{name}/settings
//	POST /settings                     the form of the settings: the panel replaces the policy of
//	                                   the project — by the path of its registration — or
//	                                   defaults.json next to the database with the content checked
//	                                   by the code of policy (record 006, section 5); 303 — done,
//	                                   400, 409 and 200 — JSON for the application (saving.go)
//	GET /assets/main.js, /assets/main.css
//	                                   the bundle of the panel — the application built from ui/
//	                                   (record 008); another file under /assets is 404
//
// The pages of the settings read their model first, as the list and the card do (record 008,
// section 3, point 3): a project that is not registered is 404 by its text and a database that
// cannot be read is 503 with the cause — text, without the document —, so the application does
// not load over a model it could not read; otherwise the document is the same whatever the files
// hold.
//
// The lists are filtered by the query parameters milestone and stage and ordered by sort:
// number is the order by the number of the issue, anything else — the newest first. The
// project of an address is looked up by its name owner/name ignoring the case.
func Handler(reader *Reader, auth *Auth) http.Handler {
	p := &panel{reader: reader}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", p.home)
	mux.HandleFunc("GET /state.json", p.homeJSON)
	mux.HandleFunc("GET /projects/{owner}/{name}/tasks", p.listPage)
	mux.HandleFunc("GET /projects/{owner}/{name}/state.json", p.stateJSON)
	mux.HandleFunc("GET /projects/{owner}/{name}/settings.json", p.projectSettingsJSON)
	mux.HandleFunc("GET /projects/{owner}/{name}/settings", p.projectSettingsPage)
	mux.HandleFunc("POST /projects/{owner}/{name}/settings", p.saveProjectSettings)
	mux.HandleFunc("GET /projects/new", p.newProjectPage)
	mux.HandleFunc("GET /tasks", p.listPage)
	mux.HandleFunc("GET /tasks/state.json", p.stateJSON)
	mux.HandleFunc("GET /tasks/{id}", p.cardPage)
	mux.HandleFunc("GET /tasks/{id}/state.json", p.cardJSON)
	mux.HandleFunc("GET /api/tree.json", p.treeJSON)
	mux.HandleFunc("GET /settings.json", p.programSettingsJSON)
	mux.HandleFunc("GET /settings", p.programSettingsPage)
	mux.HandleFunc("POST /settings", p.saveProgramSettings)
	mux.HandleFunc("GET /assets/{file}", p.asset)
	return auth.wrap(mux)
}

// listPage answers the document at the address of the tasks of the set — the project, or the
// tasks without a project. The model is read first, as the page read it before the application:
// a project that is not registered is 404 by its text, as its model is, and the application
// does not load; otherwise the document is the same whatever the filters and the base hold.
func (p *panel) listPage(w http.ResponseWriter, r *http.Request) {
	if _, _, err := p.reader.Overview(r.Context(), scopeOf(r), filterOf(r)); err != nil {
		failed(w, err, "Проект не зарегистрирован")
		return
	}
	document(w)
}

// stateJSON answers the model of the overview of the set of the address as JSON.
func (p *panel) stateJSON(w http.ResponseWriter, r *http.Request) {
	overview, _, err := p.reader.Overview(r.Context(), scopeOf(r), filterOf(r))
	if err != nil {
		failed(w, err, "Проект не зарегистрирован")
		return
	}
	writeJSON(w, overview)
}

// home is the former address of the list: it answers 308 to the tasks of the first project by
// name — to the tasks without a project when there are any and no project is registered —,
// keeping the filters and the order of the query. When there is neither, it answers the
// document: the application draws the page that says no project is registered by the tree.
func (p *panel) home(w http.ResponseWriter, r *http.Request) {
	tree, err := p.reader.Tree(r.Context())
	if err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	scope, ok := tree.first()
	if !ok {
		document(w)
		return
	}
	filter := filterOf(r)
	moved(w, filterLink(tasksAddress(scope.Project), filter.Milestone, filter.Stage, filter.Sort))
}

// homeJSON answers 308 from the former address of the model of the overview to the model of the
// set / leads to; when there is none, the model is 404, as the page says no project exists.
func (p *panel) homeJSON(w http.ResponseWriter, r *http.Request) {
	tree, err := p.reader.Tree(r.Context())
	if err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	scope, ok := tree.first()
	if !ok {
		http.Error(w, "Проект отсутствует", http.StatusNotFound)
		return
	}
	filter := filterOf(r)
	moved(w, filterLink(stateAddress(scope.Project), filter.Milestone, filter.Stage, filter.Sort))
}

// newProjectPage answers the document at the address of the stub of the creation of a project —
// the item «Добавить новый проект» of the top menu. The application draws the stub: the panel
// creates no project, the command connect registers one (record 006, M4-08). The tree is read
// first, as every page read it: a database that cannot be read is 503 here as at the models.
func (p *panel) newProjectPage(w http.ResponseWriter, r *http.Request) {
	if _, err := p.reader.Tree(r.Context()); err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	document(w)
}

// cardPage answers the document at the address of the card of the task. The model is read
// first: a task that does not exist is 404 by its text, as its model is, and the application
// does not load; otherwise the application draws the card by …/state.json.
func (p *panel) cardPage(w http.ResponseWriter, r *http.Request) {
	if _, err := p.reader.Card(r.Context(), taskID(r)); err != nil {
		failed(w, err, "Задача отсутствует")
		return
	}
	document(w)
}

// cardJSON answers the model of the card as JSON.
func (p *panel) cardJSON(w http.ResponseWriter, r *http.Request) {
	card, err := p.reader.Card(r.Context(), taskID(r))
	if err != nil {
		failed(w, err, "Задача отсутствует")
		return
	}
	writeJSON(w, card)
}

// treeJSON answers the model of the tree of the navigation as JSON — the projects with the
// number of their tasks and the number of the tasks without a project. The application of the
// panel draws the tree and the top menu on every page by it (record 008, section 3): the
// counters of the model of the overview are counted within the filter of the page and would
// not do. The tree is read as every page reads it — Reader.Tree, one connection for reading
// only, no access to GitHub —; the model carries the name of no project of a page: the address
// shows no set of tasks.
func (p *panel) treeJSON(w http.ResponseWriter, r *http.Request) {
	tree, err := p.reader.Tree(r.Context())
	if err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	writeJSON(w, tree)
}

// projectSettingsJSON answers the model of the settings of the project of the address — its
// policy — as JSON (record 006, section 4). The project is looked up as at the model of its
// tasks: a project that is not registered is 404 by its text.
func (p *panel) projectSettingsJSON(w http.ResponseWriter, r *http.Request) {
	settings, err := p.reader.ProjectSettings(r.Context(), scopeOf(r).Project)
	if err != nil {
		failed(w, err, "Проект не зарегистрирован")
		return
	}
	writeJSON(w, settings)
}

// programSettingsJSON answers the model of the settings of the program — the defaults of the
// installation with the block «Окружение стенда» — as JSON. A database that cannot be read is
// 503 with the cause, as at every model: the number of the projects that take a key from the
// defaults is read from it.
func (p *panel) programSettingsJSON(w http.ResponseWriter, r *http.Request) {
	settings, err := p.reader.DefaultsSettings(r.Context())
	if err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	writeJSON(w, settings)
}

// projectSettingsPage answers the document at the address of the page of the settings of the
// project (record 008-5): the application draws the page by the model at …/settings.json and
// sends the form of the settings to this address. The model is read first, as the list reads
// its own: a project that is not registered is 404 by its text, as its model is, and the
// application does not load; otherwise the document is the same whatever the files hold.
func (p *panel) projectSettingsPage(w http.ResponseWriter, r *http.Request) {
	if _, err := p.reader.ProjectSettings(r.Context(), scopeOf(r).Project); err != nil {
		failed(w, err, "Проект не зарегистрирован")
		return
	}
	document(w)
}

// programSettingsPage answers the document at the address of the page of the settings of the
// program: the application draws the page by /settings.json and sends the form of the settings
// to this address. The model is read first, as the project page reads its own: a database that
// cannot be read is 503 with the cause.
func (p *panel) programSettingsPage(w http.ResponseWriter, r *http.Request) {
	if _, err := p.reader.DefaultsSettings(r.Context()); err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	document(w)
}

// saveProjectSettings handles the POST of the form of the settings of the project: the saving
// replaces the file of its policy — the path of the registration, never of a request (record 006,
// section 5, point 2) — and the success answers 303 to the page. A project that is not registered
// is 404 by its text, as its model is.
func (p *panel) saveProjectSettings(w http.ResponseWriter, r *http.Request) {
	p.saveSettings(w, r, func(ctx context.Context, st *store.Store) (savingTarget, error) {
		project, err := st.ProjectByName(ctx, scopeOf(r).Project)
		if err != nil {
			return savingTarget{}, err
		}
		return savingTarget{path: project.PolicyPath, project: project.Name, rows: leaves(policy.Keys()),
			address: projectAddress(project.Name, "/settings")}, nil
	}, "Проект не зарегистрирован")
}

// saveProgramSettings handles the POST of the form of the settings of the program: the saving
// replaces the file of the defaults of the installation — defaults.json next to the database —,
// checked with the policy of every registered project (record 006, section 5, point 4; П1), and
// the success answers 303 to the page.
func (p *panel) saveProgramSettings(w http.ResponseWriter, r *http.Request) {
	p.saveSettings(w, r, func(ctx context.Context, st *store.Store) (savingTarget, error) {
		projects, err := st.Projects(ctx)
		if err != nil {
			return savingTarget{}, err
		}
		target := savingTarget{path: policy.DefaultsPath(st.Path()), rows: leaves(policy.SettingKeys()),
			registered: []policy.Registered{}, address: settingsAddress}
		for _, project := range projects {
			target.registered = append(target.registered, policy.Registered{Name: project.Name, Path: project.PolicyPath})
		}
		return target, nil
	}, "Проект отсутствует")
}

// assets are the files the panel answers under /assets, by name: the type of the content and
// the embedded bytes — the bundle of the panel alone (record 008, section 2): the former style
// sheet of the pages of the settings, panel.css, left with the templates (008-4, 008-5). Another
// name is 404, as any unknown path. The embedded document of the bundle is not among them: the
// addresses of the pages serve it.
var assets = map[string]struct {
	contentType string
	content     []byte
}{
	"main.js":  {contentType: "text/javascript; charset=utf-8", content: bundleScript},
	"main.css": {contentType: "text/css; charset=utf-8", content: bundleStyle},
}

// asset answers the static files of the panel — the bundle of the application — from what is
// embedded in the binary; another name is 404.
func (p *panel) asset(w http.ResponseWriter, r *http.Request) {
	file, known := assets[r.PathValue("file")]
	if !known {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", file.contentType)
	w.Write(file.content)
}

// document answers the embedded document — the one HTML the panel serves, at the address of
// every page (record 008, section 3). It carries no data of the pages: the application of the
// bundle reads the model at the address of the page and draws the page by it.
func document(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(indexHTML)
}

// scopeOf reads the set of the page from the path: the project of the address
// /projects/{owner}/{name}/…, or the tasks without a project under /tasks.
func scopeOf(r *http.Request) Scope {
	owner, name := r.PathValue("owner"), r.PathValue("name")
	if owner == "" || name == "" {
		return Scope{}
	}
	return Scope{Project: owner + "/" + name}
}

// projectAddress returns the address of the project under the path — /projects/<owner>/<name>
// with the two segments of the name escaped apart, so each stays one segment —, by the name as
// the database spells it.
func projectAddress(name, path string) string {
	owner, repo, _ := strings.Cut(name, "/")
	return "/projects/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + path
}

// tasksAddress returns the address of the page of tasks of the project without filters, and of
// the tasks without a project when the name is empty.
func tasksAddress(project string) string {
	if project == "" {
		return looseAddress
	}
	return projectAddress(project, "/tasks")
}

// stateAddress returns the address of the model of the page of tasks of the project, and of
// the tasks without a project when the name is empty.
func stateAddress(project string) string {
	if project == "" {
		return looseAddress + "/state.json"
	}
	return projectAddress(project, "/state.json")
}

// moved answers that the address of the request moved to target: 308 keeps the bookmarks and
// the links to the old address working.
func moved(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusPermanentRedirect)
}

// filterOf reads the filters of the query: the milestone and the stage, empty for every one,
// and the order of the list — sort asks for the order by number with its value, anything else,
// a missing or an unknown one included, is the default order, the newest first.
func filterOf(r *http.Request) Filter {
	query := r.URL.Query()
	order := SortNewest
	if query.Get("sort") == SortNumber {
		order = SortNumber
	}
	return Filter{Milestone: query.Get("milestone"), Stage: query.Get("stage"), Sort: order}
}

// taskID reads the identifier of the task from the path; an unreadable one names no task.
func taskID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// filterLink returns the address of the list of the set with the filters and the order set —
// base is the address of the list without them —: an empty value drops a filter, and only the
// order by number is named — the default one needs no parameter. The parameters stand in the
// order milestone, stage, sort: url.Values would encode them alphabetically, with sort before
// stage.
func filterLink(base, milestone, stage, sort string) string {
	var parameters []string
	add := func(name, value string) {
		if value != "" {
			parameters = append(parameters, name+"="+url.QueryEscape(value))
		}
	}
	add("milestone", milestone)
	add("stage", stage)
	if sort == SortNumber {
		add("sort", sort)
	}
	if len(parameters) == 0 {
		return base
	}
	return base + "?" + strings.Join(parameters, "&")
}

// writeJSON answers the model as JSON.
func writeJSON(w http.ResponseWriter, model any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(model)
}

// failed answers why a page could not be built: a task or a project that does not exist is 404
// with the text missing — the subject of the page; a database of a former schema and a storage
// that cannot be opened are 503 with the cause and the next step. The panel keeps running and
// tries again on the next request.
func failed(w http.ResponseWriter, err error, missing string) {
	switch {
	case errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalid):
		http.Error(w, missing, http.StatusNotFound)
	case errors.Is(err, store.ErrSchema):
		http.Error(w, err.Error()+". Панель читает базу и не обновляет схему: запустите координатор этой версии, "+
			"он дополнит схему, и обновите страницу.", http.StatusServiceUnavailable)
	default:
		http.Error(w, "База недоступна: "+err.Error()+". Панель повторит открытие при следующем запросе; "+
			"если координатор остановлен, запустите его.", http.StatusServiceUnavailable)
	}
}
