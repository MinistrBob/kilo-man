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

//go:embed templates/layout.html templates/list.html templates/card.html
var pages embed.FS

//go:embed static/panel.css
var styleSheet []byte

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

// layoutData is the data of the layout every page is built by: the panel of the navigation on
// the left and the working area on the right, where the page puts its content.
type layoutData struct {
	// Refresh is the seconds after which the browser reloads the page.
	Refresh int
	// Title is the title of the page in the browser.
	Title string
	// Nav is the panel of the navigation.
	Nav navigation
	// Crumbs are the breadcrumbs, the first line of the working area. Every link but the last
	// leads to its page; the last is the open page itself and is text. A page at the root of
	// the panel has none.
	Crumbs []Crumb
}

// navigation is the panel of the navigation: the item «Задачи», the stages and the milestones.
type navigation struct {
	Tasks      Item
	Stages     []Item
	Milestones []Item
}

// Item is one item of the navigation: the label, the address and whether the page it leads to
// is the open one. Count is the number of the tasks that open by the address, shown when
// Counted is set: the milestones have no counter.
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
	// Order is the link of the switch of the order of the list over the table: it offers the
	// other order and keeps the filters of the milestone and the stage.
	Order Choice
	// Milestones are the links of the filter by milestone.
	Milestones []Choice
	// Stages are the links of the filter by stage.
	Stages []Choice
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

// Handler returns the HTTP handler of the panel. Every page and every JSON answer asks for
// the credentials of the owner first. The pages reload themselves after refreshSeconds.
//
//	GET /                        the overview with the list of the tasks
//	GET /tasks/{id}              the card of the task with its history
//	GET /state.json              the model of the overview as JSON
//	GET /tasks/{id}/state.json   the model of the card as JSON
//	GET /assets/panel.css        the style sheet of the pages
//
// The list is filtered by the query parameters milestone and stage and ordered by sort:
// number is the order by the number of the issue, anything else — the newest first.
func Handler(reader *Reader, auth *Auth) http.Handler {
	p := &panel{reader: reader, templates: map[string]*template.Template{
		"list": page("list"), "card": page("card")}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", p.listPage)
	mux.HandleFunc("GET /state.json", p.stateJSON)
	mux.HandleFunc("GET /tasks/{id}", p.cardPage)
	mux.HandleFunc("GET /tasks/{id}/state.json", p.cardJSON)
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

// listPage shows the overview with the tasks the filters of the query select, in the order
// the query asks for.
func (p *panel) listPage(w http.ResponseWriter, r *http.Request) {
	filter := filterOf(r)
	overview, err := p.reader.Overview(r.Context(), filter)
	if err != nil {
		failed(w, err)
		return
	}
	view := listView{Overview: overview, Layout: layoutData{Refresh: refreshSeconds, Title: "kilo-man — задачи",
		Nav: navigationOf(overview, filter)}}
	// The switch over the table offers the other order and keeps the filters.
	view.Order = Choice{Label: "По номеру", URL: filterLink(filter.Milestone, filter.Stage, SortNumber)}
	if filter.Sort == SortNumber {
		view.Order = Choice{Label: "Сначала новые", URL: filterLink(filter.Milestone, filter.Stage, "")}
	}
	view.Milestones = append(view.Milestones, Choice{Label: "Все вехи", URL: filterLink("", filter.Stage, filter.Sort),
		Active: filter.Milestone == ""})
	for _, milestone := range overview.Milestones {
		view.Milestones = append(view.Milestones, Choice{Label: milestone,
			URL: filterLink(milestone, filter.Stage, filter.Sort), Active: milestone == filter.Milestone})
	}
	view.Stages = append(view.Stages, Choice{Label: "Все стадии", URL: filterLink(filter.Milestone, "", filter.Sort),
		Active: filter.Stage == ""})
	for _, stage := range stages {
		view.Stages = append(view.Stages, Choice{Label: StageLabel(stage),
			URL: filterLink(filter.Milestone, stage, filter.Sort), Active: stage == filter.Stage})
	}
	p.render(w, "list", view)
}

// stateJSON answers the model of the overview as JSON.
func (p *panel) stateJSON(w http.ResponseWriter, r *http.Request) {
	overview, err := p.reader.Overview(r.Context(), filterOf(r))
	if err != nil {
		failed(w, err)
		return
	}
	writeJSON(w, overview)
}

// cardPage shows the card of the task with its history: the breadcrumbs lead to it, the table
// of contents names the sections of the card, and the panel of the navigation is the one of the
// list without filters.
func (p *panel) cardPage(w http.ResponseWriter, r *http.Request) {
	card, overview, err := p.reader.CardWithOverview(r.Context(), taskID(r))
	if err != nil {
		failed(w, err)
		return
	}
	view := cardView{Card: card, Contents: contentsOf(card), Layout: layoutData{Refresh: refreshSeconds,
		Title: fmt.Sprintf("kilo-man — задача #%d", card.Number), Nav: navigationOf(overview, Filter{}),
		Crumbs: []Crumb{{Label: "Задачи", URL: "/"}, {Label: fmt.Sprintf("#%d %s", card.Number, card.Title)}}}}
	p.render(w, "card", view)
}

// cardJSON answers the model of the card as JSON.
func (p *panel) cardJSON(w http.ResponseWriter, r *http.Request) {
	card, err := p.reader.Card(r.Context(), taskID(r))
	if err != nil {
		failed(w, err)
		return
	}
	writeJSON(w, card)
}

// asset answers the style sheet of the pages, the only file under /assets; another name is
// 404, as any unknown path.
func (p *panel) asset(w http.ResponseWriter, r *http.Request) {
	if name := r.PathValue("file"); name != "panel.css" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Write(styleSheet)
}

// navigationOf returns the panel of the navigation of a page over the overview. «Задачи» leads
// to the list without filters and in the default order and counts every task of the database.
// An item of a stage leads to the list with the stage, keeping the milestone and the order of
// the filter, and counts the tasks that open by its link; an item of a milestone keeps the
// stage and the order of the filter. The open items are the chosen values of the filter; when
// it chooses none, «Задачи» is the open one.
func navigationOf(overview Overview, filter Filter) navigation {
	nav := navigation{Tasks: Item{Label: "Задачи", URL: "/",
		Active: filter.Milestone == "" && filter.Stage == "", Counted: true, Count: overview.Nav.Tasks},
		Stages: []Item{}, Milestones: []Item{}}
	for _, counter := range overview.Nav.Stages {
		nav.Stages = append(nav.Stages, Item{Label: StageLabel(counter.Stage),
			URL:    filterLink(filter.Milestone, counter.Stage, filter.Sort),
			Active: counter.Stage == filter.Stage, Counted: true, Count: counter.Count})
	}
	for _, milestone := range overview.Milestones {
		nav.Milestones = append(nav.Milestones, Item{Label: milestone,
			URL: filterLink(milestone, filter.Stage, filter.Sort), Active: milestone == filter.Milestone})
	}
	return nav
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

// filterLink returns the address of the list with the filters and the order set: an empty value
// drops a filter, and only the order by number is named — the default one needs no parameter.
// The parameters stand in the order milestone, stage, sort: url.Values would encode them
// alphabetically, with sort before stage.
func filterLink(milestone, stage, sort string) string {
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
		return "/"
	}
	return "/?" + strings.Join(parameters, "&")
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

// failed answers why a page could not be built: a task that does not exist is 404; a database
// of a former schema and a storage that cannot be opened are 503 with the cause and the next
// step. The panel keeps running and tries again on the next request.
func failed(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrInvalid):
		http.Error(w, "Задача отсутствует", http.StatusNotFound)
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
