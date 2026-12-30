package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// refreshSeconds is how often the browser reloads a page: the panel shows a change within
// 30 seconds after the coordinator saved it.
const refreshSeconds = 20

// layoutTemplate is the name of the template of the layout, the file layout.html: every page
// is parsed together with it and executes it with its data.
const layoutTemplate = "layout.html"

//go:embed templates/layout.html templates/list.html templates/card.html templates/no-projects.html templates/new-project.html
var pages embed.FS

//go:embed static/panel.css
var styleSheet []byte

// bundleScript, bundleStyle and indexHTML are the bundle of the panel — the application the
// owner's browser runs, built from ui/ (record 008): the one module, its style sheet and the
// embedded document that connects them. They are committed next to the sources of the panel, so
// the build and the tests need no Node. The document is not a file under /assets: the records
// 008-4 and 008-5 serve it at the addresses of the pages; until then the pages stay templates.
//
//go:embed static/main.js
var bundleScript []byte

//go:embed static/main.css
var bundleStyle []byte

//go:embed static/index.html
var indexHTML []byte

// funcs are the functions of the pages beyond the data: the labels and the time in UTC.
var funcs = template.FuncMap{
	"stage": StageLabel,
	"kind":  KindLabel,
	"ci":    StateLabel,
	"call":  CallStateLabel,
	"short": shortSHA,
	"time":  stamp,
}

// stages are the values of the filter by stage, the queue of the tasks without an attempt first.
var stages = []string{Queue, store.StageDeveloping, store.StageWaitingPR, store.StageWaitingPRCI,
	store.StageWaitingReview, store.StageReviewing, store.StageRework, store.StageReviewed,
	store.StageNeedsHuman, store.StageTargetCI, store.StageClosing, store.StageUnsuccessful, store.StageDone}

// panel serves the pages and the JSON answers of the models from the reader.
type panel struct {
	reader *Reader
	// templates are the templates of the pages by name, each parsed together with the layout.
	templates map[string]*template.Template
}

// layoutData is the data of the layout every page is built by: the top menu, the tree of the
// navigation on the left and the working area on the right, where the page puts its content.
// The top menu is the same on every page and takes nothing from the data.
type layoutData struct {
	// Refresh is the seconds after which the browser reloads the page.
	Refresh int
	// Title is the title of the page in the browser.
	Title string
	// Nav is the tree of the navigation.
	Nav navigation
	// Crumbs are the breadcrumbs, the first line of the working area. Every link but the last
	// leads to its page; the last is the open page itself and is text. A page at the root of
	// the panel has none.
	Crumbs []Crumb
}

// navigation is the tree of the navigation panel: the registered projects by name, each with
// the items «Задачи» and «Настройки»; the item «Без проекта» with its «Задачи» alone while
// there are tasks without a project; and the last item, «Настройки» of the program. The stages
// and the milestones are the filters of the working area of the list, not items of the tree.
type navigation struct {
	Projects []projectItems
	// Loose is the item «Без проекта»; nil when there are no tasks without a project.
	Loose *projectItems
	// Settings is the item «Настройки» of the program.
	Settings Item
}

// projectItems is the name of a project of the tree — a text, not a link: the item «Задачи»
// under it already leads to the tasks — with the items under it.
type projectItems struct {
	Name     string
	Tasks    Item
	Settings Item
}

// Item is one item of the navigation: the label, the address and whether the page it leads to
// is the open one. Count is the number of the tasks that open by the address, shown when
// Counted is set: only «Задачи» counts, the other items have no counter.
type Item struct {
	Label   string
	URL     string
	Active  bool
	Counted bool
	Count   int
}

// Crumb is one link of the breadcrumbs: the text and the address, empty for the last link.
type Crumb struct {
	Label string
	URL   string
}

// Section is one section of the card in its table of contents: the identifier of the section
// on the page and its title.
type Section struct {
	ID    string
	Title string
}

// listView is the data of the list page.
type listView struct {
	Layout layoutData
	Overview
	// Heading is the heading of the working area: «Задачи — owner/name» or «Задачи без проекта».
	Heading string
	// Order is the link of the switch of the order of the list over the table: it offers the
	// other order and keeps the filters of the milestone and the stage.
	Order Choice
	// Milestones are the links of the filter by milestone.
	Milestones []Choice
	// Stages are the links of the filter by stage.
	Stages []Choice
}

// plainView is the data of a page that holds nothing but the layout — the tree of the
// navigation alone —: the content is the same whatever the database holds, as on the page that
// says no project is registered and on the stub of the new project.
type plainView struct {
	Layout layoutData
}

// cardView is the data of the card page.
type cardView struct {
	Layout layoutData
	Card
	// Contents is the table of contents: the sections the card has.
	Contents []Section
}

// Choice is one link of a filter: the label, the address and whether it is selected.
type Choice struct {
	Label  string
	URL    string
	Active bool
}

// Addresses of the pages outside the projects: the tasks without a project, the settings of
// the program — the latter is served by its own record — and the stub of the new project — the
// page is outside the tree of the navigation, no item of it leads there; the addresses of a
// project are built by projectAddress.
const (
	looseAddress      = "/tasks"
	settingsAddress   = "/settings"
	newProjectAddress = "/projects/new"
)

// How the panel names the tasks without a project: looseName is the item of the tree,
// looseHeading — the heading of their page and the first crumb of the card of such a task.
const (
	looseName    = "Без проекта"
	looseHeading = "Задачи без проекта"
)

// Handler returns the HTTP handler of the panel. Every page and every JSON answer asks for
// the credentials of the owner first. The pages reload themselves after refreshSeconds.
//
//	GET /                              308 to the tasks of the first project by name — to the
//	                                   tasks without a project when there are any and no project
//	                                   is registered —, or the page «Проекты не зарегистрированы»
//	GET /state.json                    308 to the model of the same set
//	GET /projects/{owner}/{name}/tasks the overview with the tasks of the project
//	GET /projects/new                  the stub «Добавление проекта»: the panel creates no
//	                                   project — the command connect registers one
//	GET /tasks                         the overview with the tasks without a project
//	GET /tasks/{id}                    the card of the task with its history
//	GET /projects/{owner}/{name}/state.json, /tasks/state.json
//	                                   the model of the overview as JSON
//	GET /tasks/{id}/state.json         the model of the card as JSON
//	GET /api/tree.json                 the model of the tree of the navigation as JSON — the
//	                                   projects with the number of their tasks and the tasks
//	                                   without a project —, for the application of the panel
//	                                   (record 008)
//	GET /assets/panel.css              the style sheet of the pages
//	GET /assets/main.js, /assets/main.css
//	                                   the bundle of the panel — the application built from ui/
//	                                   (record 008); another file under /assets is 404
//
// The lists are filtered by the query parameters milestone and stage and ordered by sort:
// number is the order by the number of the issue, anything else — the newest first. The
// project of an address is looked up by its name owner/name ignoring the case.
func Handler(reader *Reader, auth *Auth) http.Handler {
	p := &panel{reader: reader, templates: map[string]*template.Template{
		"list": page("list"), "card": page("card"), "no-projects": page("no-projects"),
		"new-project": page("new-project")}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", p.home)
	mux.HandleFunc("GET /state.json", p.homeJSON)
	mux.HandleFunc("GET /projects/{owner}/{name}/tasks", p.listPage)
	mux.HandleFunc("GET /projects/{owner}/{name}/state.json", p.stateJSON)
	mux.HandleFunc("GET /projects/new", p.newProjectPage)
	mux.HandleFunc("GET /tasks", p.listPage)
	mux.HandleFunc("GET /tasks/state.json", p.stateJSON)
	mux.HandleFunc("GET /tasks/{id}", p.cardPage)
	mux.HandleFunc("GET /tasks/{id}/state.json", p.cardJSON)
	mux.HandleFunc("GET /api/tree.json", p.treeJSON)
	mux.HandleFunc("GET /assets/{file}", p.asset)
	return auth.wrap(mux)
}

// page parses the template of the page together with the layout. Every template carries the
// name of its file, so layout.html is the template that is executed: it holds the frame of the
// page and puts the content the template of the page defines into the working area.
func page(name string) *template.Template {
	return template.Must(template.New(layoutTemplate).Funcs(funcs).
		ParseFS(pages, "templates/"+layoutTemplate, "templates/"+name+".html"))
}

// listPage shows the overview of the set of the address — the project, or the tasks without a
// project — with the tasks the filters of the query select, in the order the query asks for. A
// project that is not registered is 404.
func (p *panel) listPage(w http.ResponseWriter, r *http.Request) {
	filter := filterOf(r)
	overview, tree, err := p.reader.Overview(r.Context(), scopeOf(r), filter)
	if err != nil {
		failed(w, err, "Проект не зарегистрирован")
		return
	}
	// The links of the page stand on the address of the set and keep the filters and the order.
	base := tasksAddress(tree.Project)
	view := listView{Overview: overview, Heading: listHeading(tree.Project), Layout: layoutData{
		Refresh: refreshSeconds, Title: listTitle(tree.Project), Nav: navigationOf(tree, base)}}
	// The switch over the table offers the other order and keeps the filters.
	view.Order = Choice{Label: "По номеру", URL: filterLink(base, filter.Milestone, filter.Stage, SortNumber)}
	if filter.Sort == SortNumber {
		view.Order = Choice{Label: "Сначала новые", URL: filterLink(base, filter.Milestone, filter.Stage, "")}
	}
	view.Milestones = append(view.Milestones, Choice{Label: "Все вехи", URL: filterLink(base, "", filter.Stage, filter.Sort),
		Active: filter.Milestone == ""})
	for _, milestone := range overview.Milestones {
		view.Milestones = append(view.Milestones, Choice{Label: milestone,
			URL: filterLink(base, milestone, filter.Stage, filter.Sort), Active: milestone == filter.Milestone})
	}
	view.Stages = append(view.Stages, Choice{Label: "Все стадии", URL: filterLink(base, filter.Milestone, "", filter.Sort),
		Active: filter.Stage == ""})
	for _, stage := range stages {
		view.Stages = append(view.Stages, Choice{Label: StageLabel(stage),
			URL: filterLink(base, filter.Milestone, stage, filter.Sort), Active: stage == filter.Stage})
	}
	p.render(w, "list", view)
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
// keeping the filters and the order of the query. When there is neither, it shows the page that
// says no project is registered.
func (p *panel) home(w http.ResponseWriter, r *http.Request) {
	tree, err := p.reader.Tree(r.Context())
	if err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	scope, ok := tree.first()
	if !ok {
		p.render(w, "no-projects", plainView{Layout: layoutData{Refresh: refreshSeconds,
			Title: "kilo-man — проекты не зарегистрированы", Nav: navigationOf(tree, "")}})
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

// newProjectPage shows the stub of the creation of a project — the item «Добавить новый
// проект» of the top menu. The panel creates no project: the command connect registers one, so
// the page names the command and the record that brings the creation into the panel, M4-08.
// The page stands in the layout with the tree of the registered projects and is outside the
// tree: no item of it is marked as the open page.
func (p *panel) newProjectPage(w http.ResponseWriter, r *http.Request) {
	tree, err := p.reader.Tree(r.Context())
	if err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	p.render(w, "new-project", plainView{Layout: layoutData{Refresh: refreshSeconds,
		Title: "kilo-man — добавление проекта", Nav: navigationOf(tree, newProjectAddress)}})
}

// cardPage shows the card of the task with its history: the breadcrumbs lead to the tasks of
// the set of the task, the table of contents names the sections of the card, and the tree of
// the navigation marks the item «Задачи» of that set.
func (p *panel) cardPage(w http.ResponseWriter, r *http.Request) {
	card, tree, err := p.reader.CardWithTree(r.Context(), taskID(r))
	if err != nil {
		failed(w, err, "Задача отсутствует")
		return
	}
	base := tasksAddress(tree.Project)
	view := cardView{Card: card, Contents: contentsOf(card), Layout: layoutData{Refresh: refreshSeconds,
		Title: fmt.Sprintf("kilo-man — задача #%d", card.Number), Nav: navigationOf(tree, base),
		Crumbs: []Crumb{{Label: rootCrumb(tree.Project), URL: base},
			{Label: fmt.Sprintf("#%d %s", card.Number, card.Title)}}}}
	p.render(w, "card", view)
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
// only, no access to GitHub —; the model is the Tree the pages build the navigation of, with
// the name of no project of a page: the address shows no set of tasks.
func (p *panel) treeJSON(w http.ResponseWriter, r *http.Request) {
	tree, err := p.reader.Tree(r.Context())
	if err != nil {
		failed(w, err, "Проект отсутствует")
		return
	}
	writeJSON(w, tree)
}

// assets are the files the panel answers under /assets, by name: the type of the content and
// the embedded bytes. Another name is 404, as any unknown path. The embedded document of the
// bundle is not among them — the records 008-4 and 008-5 serve it at the addresses of the pages.
var assets = map[string]struct {
	contentType string
	content     []byte
}{
	"panel.css": {contentType: "text/css; charset=utf-8", content: styleSheet},
	"main.js":   {contentType: "text/javascript; charset=utf-8", content: bundleScript},
	"main.css":  {contentType: "text/css; charset=utf-8", content: bundleStyle},
}

// asset answers the static files of the panel — the style sheet of the pages and the bundle of
// the application — from what is embedded in the binary; another name is 404.
func (p *panel) asset(w http.ResponseWriter, r *http.Request) {
	file, known := assets[r.PathValue("file")]
	if !known {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", file.contentType)
	w.Write(file.content)
}

// navigationOf returns the tree of the navigation over the projects the reader counted. The
// item whose address is the one of the open page is marked as the open one — «Задачи» of the
// project of the page or of the tasks without a project —; a page outside the tree, as the one
// that says no project is registered and the stub of the new project, marks none. «Задачи»
// leads to the list without filters and in the default order and counts every task of its set:
// as many as open by its link. The links are built by the names of the projects as the
// database spells them.
func navigationOf(tree Tree, open string) navigation {
	nav := navigation{Projects: []projectItems{},
		Settings: Item{Label: "Настройки", URL: settingsAddress, Active: settingsAddress == open}}
	for _, project := range tree.Projects {
		tasks, settings := projectAddress(project.Name, "/tasks"), projectAddress(project.Name, "/settings")
		nav.Projects = append(nav.Projects, projectItems{Name: project.Name,
			Tasks:    Item{Label: "Задачи", URL: tasks, Active: tasks == open, Counted: true, Count: project.Tasks},
			Settings: Item{Label: "Настройки", URL: settings, Active: settings == open}})
	}
	if tree.Loose > 0 {
		nav.Loose = &projectItems{Name: looseName, Tasks: Item{Label: "Задачи", URL: looseAddress,
			Active: looseAddress == open, Counted: true, Count: tree.Loose}}
	}
	return nav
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

// stateAddress returns the address of the model of the page of tasks of the project, and of the
// tasks without a project when the name is empty.
func stateAddress(project string) string {
	if project == "" {
		return looseAddress + "/state.json"
	}
	return projectAddress(project, "/state.json")
}

// listHeading is the heading of the working area of the page of tasks: «Задачи — owner/name»,
// or «Задачи без проекта».
func listHeading(project string) string {
	if project == "" {
		return looseHeading
	}
	return "Задачи — " + project
}

// listTitle is the title of the page of tasks in the browser.
func listTitle(project string) string {
	if project == "" {
		return "kilo-man — задачи без проекта"
	}
	return "kilo-man — задачи — " + project
}

// rootCrumb is the first crumb of the card of a task of the project: the name of the project as
// the link to its tasks; the card of a task without a project starts with the name of their page.
func rootCrumb(project string) string {
	if project == "" {
		return looseHeading
	}
	return project
}

// moved answers that the address of the request moved to target: 308 keeps the bookmarks and
// the links to the old address working.
func moved(w http.ResponseWriter, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusPermanentRedirect)
}

// contentsOf returns the table of contents of the card: the sections the card has. «Вопрос
// владельцу» and «Решение по исключению» are there when the card has what to show in them, as
// on the card itself; CI, «Запуски ролей» and «История» are there always.
func contentsOf(card Card) []Section {
	var contents []Section
	if card.Question != nil {
		contents = append(contents, Section{ID: "question", Title: "Вопрос владельцу"})
	}
	if card.Resolution != nil || card.Attempts != nil {
		contents = append(contents, Section{ID: "resolution", Title: "Решение по исключению"})
	}
	return append(contents, Section{ID: "ci", Title: "CI"}, Section{ID: "calls", Title: "Запуски ролей"},
		Section{ID: "history", Title: "История"})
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

// render answers the page as HTML: the layout executed with the data. The template of the page
// defines the content the layout puts into the working area.
func (p *panel) render(w http.ResponseWriter, name string, data any) {
	var body bytes.Buffer
	if err := p.templates[name].ExecuteTemplate(&body, layoutTemplate, data); err != nil {
		log.Printf("страница %s не собрана: %v", name, err)
		http.Error(w, "Страница не собрана", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(body.Bytes())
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

// shortSHA shortens a commit to the prefix GitHub shows.
func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// stamp writes the time in UTC for the owner; the zero time is a dash.
func stamp(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.UTC().Format("2006-01-02 15:04:05 UTC")
}
