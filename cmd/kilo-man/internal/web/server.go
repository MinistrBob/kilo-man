package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/store"
)

// refreshSeconds is how often the browser reloads a page: the panel shows a change within
// 30 seconds after the coordinator saved it.
const refreshSeconds = 20

//go:embed templates/list.html templates/card.html
var pages embed.FS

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
	list   *template.Template
	card   *template.Template
}

// listView is the data of the list page.
type listView struct {
	Overview
	// Refresh is the seconds after which the browser reloads the page.
	Refresh int
	// Milestones are the links of the filter by milestone.
	Milestones []Choice
	// Stages are the links of the filter by stage.
	Stages []Choice
}

// cardView is the data of the card page.
type cardView struct {
	Card
	// Refresh is the seconds after which the browser reloads the page.
	Refresh int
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
//
// The list is filtered by the query parameters milestone and stage.
func Handler(reader *Reader, auth *Auth) http.Handler {
	p := &panel{reader: reader, list: page("list"), card: page("card")}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", p.listPage)
	mux.HandleFunc("GET /state.json", p.stateJSON)
	mux.HandleFunc("GET /tasks/{id}", p.cardPage)
	mux.HandleFunc("GET /tasks/{id}/state.json", p.cardJSON)
	return auth.wrap(mux)
}

// page parses the template of the page with the functions of the pages. The template carries
// the name of its file, so the file is the template that is executed.
func page(name string) *template.Template {
	return template.Must(template.New(name+".html").Funcs(funcs).ParseFS(pages, "templates/"+name+".html"))
}

// listPage shows the overview with the tasks the filters of the query select.
func (p *panel) listPage(w http.ResponseWriter, r *http.Request) {
	filter := filterOf(r)
	overview, err := p.reader.Overview(r.Context(), filter)
	if err != nil {
		failed(w, err)
		return
	}
	view := listView{Overview: overview, Refresh: refreshSeconds}
	view.Milestones = append(view.Milestones, Choice{Label: "Все вехи", URL: filterLink("", filter.Stage),
		Active: filter.Milestone == ""})
	for _, milestone := range overview.Milestones {
		view.Milestones = append(view.Milestones, Choice{Label: milestone, URL: filterLink(milestone, filter.Stage),
			Active: milestone == filter.Milestone})
	}
	view.Stages = append(view.Stages, Choice{Label: "Все стадии", URL: filterLink(filter.Milestone, ""),
		Active: filter.Stage == ""})
	for _, stage := range stages {
		view.Stages = append(view.Stages, Choice{Label: StageLabel(stage), URL: filterLink(filter.Milestone, stage),
			Active: stage == filter.Stage})
	}
	p.render(w, p.list, view)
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

// cardPage shows the card of the task with its history.
func (p *panel) cardPage(w http.ResponseWriter, r *http.Request) {
	card, err := p.reader.Card(r.Context(), taskID(r))
	if err != nil {
		failed(w, err)
		return
	}
	p.render(w, p.card, cardView{Card: card, Refresh: refreshSeconds})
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

// filterOf reads the filters of the query: the milestone and the stage, empty for every one.
func filterOf(r *http.Request) Filter {
	query := r.URL.Query()
	return Filter{Milestone: query.Get("milestone"), Stage: query.Get("stage")}
}

// taskID reads the identifier of the task from the path; an unreadable one names no task.
func taskID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id
}

// filterLink returns the address of the list with the filters set; an empty value drops one.
func filterLink(milestone, stage string) string {
	query := url.Values{}
	if milestone != "" {
		query.Set("milestone", milestone)
	}
	if stage != "" {
		query.Set("stage", stage)
	}
	if encoded := query.Encode(); encoded != "" {
		return "/?" + encoded
	}
	return "/"
}

// render answers the page executed with the data as HTML.
func (p *panel) render(w http.ResponseWriter, tpl *template.Template, data any) {
	var body bytes.Buffer
	if err := tpl.ExecuteTemplate(&body, tpl.Name(), data); err != nil {
		log.Printf("страница %s не собрана: %v", tpl.Name(), err)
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
