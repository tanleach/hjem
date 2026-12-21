package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

//go:embed web/page.html web/style.css web/item-types.js web/sidebar.js web/quick-add.js web/quick-value.js
var assets embed.FS

const localTime = "2006-01-02T15:04"
const quickAddItemCookie = "hjem_quick_add_item"

type app struct {
	db           *store
	location     *time.Location
	template     *template.Template
	hideChildren bool
}

type page struct {
	View, Title, Error, Zone string
	Item                     item
	Items                    []item
	Children                 []item
	HideChildren             bool
	Groups                   []itemGroup
	Relationships            []relationship
	Event                    event
	Events                   []event
	Kinds, RecentKinds       []string
	QuickButtons             map[int64]quickButtons
	ValueCare                bool
	CareButtons              map[int64]careButtons
	Insights                 map[int64][]careDay
	DuplicateID              int64
	Duplicate                event
	ItemSelection            int64
	ItemUnavailable          bool
	When                     string
	FilterItem, FilterKind   string
	Query                    string
	From, Through            string
	Previous, Next           string
	PinReturn                string
	Reminder                 maintenanceReminder
	Reminders                []maintenanceStatus
	ReturnMaintenance        bool
	CareSummaries            map[int64]careSummary
	CareEvents               map[int64][]event
	CareStretches            map[int64][]careStretch
	CareDate                 time.Time
	CarePrevious, CareNext   string
	CareToday                bool
	CanUndoCare, CareUndone  bool
	SummaryTime              time.Time
	Feeding                  feedingFields
	Measurement              measurementFields
	Growth                   map[int64]growthSummary
}

type itemGroup struct {
	Kind      string
	Items     []item
	Favorites bool
}

// groupItems preserves the name order from store.items in every group.
func groupItems(items []item) []itemGroup {
	var groups []itemGroup
	groupIndex := make(map[string]int)
	favorites := itemGroup{Favorites: true}
	for _, value := range items {
		if value.Archived {
			continue
		}
		index, exists := groupIndex[value.Kind]
		if !exists {
			index = len(groups)
			groupIndex[value.Kind] = index
			groups = append(groups, itemGroup{Kind: value.Kind})
		}
		groups[index].Items = append(groups[index].Items, value)
		if value.Pinned {
			favorites.Items = append(favorites.Items, value)
		}
	}
	slices.SortFunc(groups, func(a, b itemGroup) int {
		return cmp.Or(strings.Compare(strings.ToLower(a.Kind), strings.ToLower(b.Kind)), strings.Compare(a.Kind, b.Kind))
	})
	if len(favorites.Items) > 0 {
		groups = slices.Insert(groups, 0, favorites)
	}
	return groups
}

func newApp(db *store, location *time.Location) *app {
	tmpl := template.New("page.html").Funcs(template.FuncMap{
		"isChild": func(kind string) bool { return strings.EqualFold(kind, childItemKind) },
		"buttonRows": func(set quickButtons) [12]string {
			var rows [12]string
			copy(rows[:], set.Kinds)
			return rows
		},
		"when": func(epoch int64) string {
			return time.Unix(epoch, 0).In(location).Format("Jan 2, 2006, 3:04 PM MST")
		},
		"careClock": func(epoch int64) string {
			return time.Unix(epoch, 0).In(location).Format("3:04 PM MST")
		},
		"careDayURL": careDayURL,
		"iso":        func(epoch int64) string { return time.Unix(epoch, 0).UTC().Format(time.RFC3339) },
		"ago":        activityAgo,
		"duration":   careDuration,
	})
	return &app{db: db, location: location, template: template.Must(tmpl.ParseFS(assets, "web/page.html"))}
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", a.timeline)
	mux.HandleFunc("GET /quick-value.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "web/quick-value.js")
	})
	if !a.hideChildren {
		mux.HandleFunc("GET /quick-add", a.quickAdd)
		mux.HandleFunc("POST /quick-add", a.saveEvent)
		mux.HandleFunc("POST /quick-add/undo", a.undoCare)
		mux.HandleFunc("GET /quick-add.js", func(w http.ResponseWriter, r *http.Request) {
			http.ServeFileFS(w, r, assets, "web/quick-add.js")
		})
	}
	mux.HandleFunc("GET /items", a.items)
	mux.HandleFunc("GET /items/new", a.itemForm)
	mux.HandleFunc("POST /items", a.saveItem)
	mux.HandleFunc("GET /items/{id}", a.timeline)
	mux.HandleFunc("GET /items/{id}/edit", a.itemForm)
	mux.HandleFunc("POST /items/{id}", a.saveItem)
	mux.HandleFunc("POST /items/{id}/pin", a.pinItem)
	mux.HandleFunc("POST /items/{id}/buttons", a.saveQuickButtons)
	mux.HandleFunc("POST /items/{id}/buttons/visibility", a.quickButtonVisibility)
	mux.HandleFunc("POST /items/{id}/archive", a.archiveItem)
	mux.HandleFunc("POST /items/{id}/delete", a.deleteItem)
	mux.HandleFunc("POST /items/{id}/relationships", a.addRelationship)
	mux.HandleFunc("POST /items/{id}/relationships/{relationship}/delete", a.removeRelationship)
	mux.HandleFunc("GET /maintenance", a.maintenance)
	mux.HandleFunc("GET /maintenance/new", a.maintenanceForm)
	mux.HandleFunc("POST /maintenance", a.saveMaintenance)
	mux.HandleFunc("GET /maintenance/{id}/edit", a.maintenanceForm)
	mux.HandleFunc("POST /maintenance/{id}", a.saveMaintenance)
	mux.HandleFunc("GET /maintenance/{id}/log", a.maintenanceLog)
	mux.HandleFunc("POST /maintenance/{id}/delete", a.deleteMaintenance)
	mux.HandleFunc("GET /events/new", a.eventForm)
	mux.HandleFunc("POST /events", a.saveEvent)
	mux.HandleFunc("GET /events/{id}/edit", a.eventForm)
	mux.HandleFunc("POST /events/{id}", a.saveEvent)
	mux.HandleFunc("POST /events/{id}/delete", a.deleteEvent)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := a.db.PingContext(r.Context()); err != nil {
			http.Error(w, "Database unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("GET /style.css", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "web/style.css")
	})
	mux.HandleFunc("GET /item-types.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "web/item-types.js")
	})
	mux.HandleFunc("GET /sidebar.js", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, assets, "web/sidebar.js")
	})
	protected := http.NewCrossOriginProtection().Handler(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		// Same-origin forms need a non-null Origin on HTTP, where Fetch Metadata may be absent.
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		protected.ServeHTTP(w, r)
	})
}

func (a *app) render(w http.ResponseWriter, r *http.Request, status int, data page) {
	data.HideChildren = a.hideChildren
	items := data.Items
	if data.View != "event-form" && data.View != "items" && data.View != "quick-add" {
		var err error
		items, err = a.db.items(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
	}
	data.Groups = groupItems(items)
	if data.View == "quick-add" {
		for _, value := range items {
			if !value.Archived && strings.EqualFold(value.Kind, childItemKind) {
				data.Children = append(data.Children, value)
			}
		}
		isChild := func(value item) bool { return value.ID == data.ItemSelection }
		if !slices.ContainsFunc(data.Children, isChild) {
			data.ItemSelection = 0
			if len(data.Children) == 1 {
				data.ItemSelection = data.Children[0].ID
			}
		}
		if !slices.ContainsFunc(data.Children, func(value item) bool { return value.ID == data.Event.ItemID.Int64 }) {
			data.Event = event{}
		}
	}
	var output bytes.Buffer
	data.Zone = a.location.String()
	if r.Method == http.MethodGet {
		data.PinReturn = r.URL.RequestURI()
	}
	if err := a.template.Execute(&output, data); err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	output.WriteTo(w)
}

func fail(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	slog.Error("request failed", "error", err)
	http.Error(w, "Something went wrong.", http.StatusInternalServerError)
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	if raw == "" {
		return 0, true
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return 0, false
	}
	return id, true
}

func parseForm(w http.ResponseWriter, r *http.Request) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "Form is too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "Invalid form", http.StatusBadRequest)
		}
		return false
	}
	return true
}

func (a *app) timeline(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	query := r.URL.Query()
	data := page{
		View: "timeline", Title: "Household timeline",
		FilterItem: query.Get("item"), FilterKind: strings.TrimSpace(query.Get("kind")),
		Query: strings.TrimSpace(query.Get("q")),
		From:  query.Get("from"), Through: query.Get("through"),
	}
	var err error
	if id == 0 {
		data.Items, err = a.db.items(ctx)
	} else {
		data.Item, err = a.db.getItem(ctx, id)
		data.Title = data.Item.Name
	}
	if err != nil {
		fail(w, err)
		return
	}
	if id != 0 {
		data.Relationships, err = a.db.relationships(ctx, id)
		if err != nil {
			fail(w, err)
			return
		}
		if !data.Item.Archived {
			data.QuickButtons, err = a.db.quickButtons(ctx, id)
			if err != nil {
				fail(w, err)
				return
			}
			data.RecentKinds = data.QuickButtons[id].Kinds
			if len(data.RecentKinds) == 0 {
				data.RecentKinds, err = a.db.eventKinds(ctx, &id)
				if err != nil {
					fail(w, err)
					return
				}
			}
			items, err := a.db.items(ctx)
			if err != nil {
				fail(w, err)
				return
			}
			data.Items = slices.DeleteFunc(items, func(target item) bool {
				return target.ID == id || target.Archived
			})
		}
	}
	data.Kinds, err = a.db.eventKinds(ctx, nil)
	if err != nil {
		fail(w, err)
		return
	}
	filter, err := a.filters(data, query.Get("page"))
	if err != nil {
		data.Error = err.Error()
		a.render(w, r, http.StatusBadRequest, data)
		return
	}
	events, more, err := a.db.events(ctx, filter)
	if err != nil {
		fail(w, err)
		return
	}
	data.Events = events
	if id == 0 && filter.Page == 1 && filter.ItemID == nil && filter.Kind == "" &&
		filter.Query == "" && filter.From == nil && filter.Until == nil {
		now := time.Now().In(a.location)
		reminders, err := a.maintenanceStatuses(ctx, now)
		if err != nil {
			fail(w, err)
			return
		}
		for _, reminder := range reminders {
			if !reminder.Due.IsZero() && !reminder.Due.After(startOfDay(now).AddDate(0, 0, 14)) {
				data.Reminders = append(data.Reminders, reminder)
			}
			if len(data.Reminders) == 5 {
				break
			}
		}
	}
	if filter.Page > 1 {
		data.Previous = pageURL(r.URL.Path, query, filter.Page-1)
	}
	if more {
		data.Next = pageURL(r.URL.Path, query, filter.Page+1)
	}
	a.render(w, r, http.StatusOK, data)
}

func (a *app) filters(data page, pageText string) (eventFilter, error) {
	filter := eventFilter{Kind: data.FilterKind, Query: data.Query, Page: 1}
	if err := validateText("Search query", data.Query, 160, false); err != nil {
		return filter, err
	}
	if data.Item.ID != 0 {
		filter.ItemID = &data.Item.ID
	} else if data.FilterItem != "" {
		id, err := strconv.ParseInt(data.FilterItem, 10, 64)
		if err != nil || id < 0 {
			return filter, errors.New("Choose a valid item filter.")
		}
		filter.ItemID = &id
	}
	if pageText != "" {
		number, err := strconv.ParseInt(pageText, 10, 32)
		if err != nil || number < 1 || number > 1_000_000 {
			return filter, errors.New("Invalid page number.")
		}
		filter.Page = int(number)
	}
	err := setTimelineDates(&filter, a.location, data.From, data.Through)
	return filter, err
}

func setTimelineDates(filter *eventFilter, location *time.Location, from, through string) error {
	if from != "" {
		start, err := time.ParseInLocation(time.DateOnly, from, location)
		if err != nil {
			return errors.New("Enter a valid start date.")
		}
		epoch := start.Unix()
		filter.From = &epoch
	}
	if through != "" {
		end, err := time.ParseInLocation(time.DateOnly, through, location)
		if err != nil {
			return errors.New("Enter a valid end date.")
		}
		epoch := end.AddDate(0, 0, 1).Unix()
		filter.Until = &epoch
	}
	if from != "" && through != "" && from > through {
		return errors.New("The start date must be on or before the end date.")
	}
	return nil
}

func pageURL(path string, query url.Values, number int) string {
	query.Set("page", strconv.Itoa(number))
	return (&url.URL{Path: path, RawQuery: query.Encode()}).String()
}

func (a *app) items(w http.ResponseWriter, r *http.Request) {
	items, err := a.db.items(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	a.render(w, r, http.StatusOK, page{View: "items", Title: "Tracked items", Items: items})
}

func (a *app) itemForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	data := page{View: "item-form", Title: "Add item"}
	if id != 0 {
		value, err := a.db.getItem(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		data.Item = value
		data.Title = "Edit item"
	} else if r.URL.Query().Get("kind") == "child" {
		data.Item.Kind = childItemKind
	}
	a.render(w, r, http.StatusOK, data)
}

func (a *app) saveItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	value := item{
		ID: id, Name: field(r, "name"), Kind: field(r, "kind"), Notes: field(r, "notes"),
	}
	if err := validateItem(value); err != nil {
		a.invalidItem(w, r, value, err)
		return
	}
	id, err := a.db.saveItem(r.Context(), value)
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, itemURL(id), http.StatusSeeOther)
}

func validateItem(value item) error {
	if err := validateText("Name", value.Name, 100, true); err != nil {
		return err
	}
	if err := validateText("Item type", value.Kind, 80, true); err != nil {
		return err
	}
	return validateText("Notes", value.Notes, 4000, false)
}

func (a *app) invalidItem(w http.ResponseWriter, r *http.Request, value item, err error) {
	title := "Add item"
	if value.ID != 0 {
		title = "Edit item"
	}
	a.render(w, r, http.StatusUnprocessableEntity, page{View: "item-form", Title: title, Item: value, Error: err.Error()})
}

func (a *app) pinItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	action := field(r, "action")
	if action != "pin" && action != "unpin" {
		http.Error(w, "Choose pin or unpin.", http.StatusBadRequest)
		return
	}
	if err := a.db.setPinned(r.Context(), id, action == "pin"); err != nil {
		fail(w, err)
		return
	}
	destination := itemURL(id)
	if back, err := url.ParseRequestURI(field(r, "return")); err == nil && !back.IsAbs() &&
		strings.HasPrefix(back.Path, "/") && !strings.HasPrefix(back.Path, "//") &&
		!strings.Contains(back.Path, "\\") {
		destination = back.RequestURI()
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

func (a *app) archiveItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	action := field(r, "action")
	if action != "archive" && action != "restore" {
		http.Error(w, "Choose archive or restore.", http.StatusBadRequest)
		return
	}
	if err := a.db.setArchived(r.Context(), id, action == "archive"); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, itemURL(id), http.StatusSeeOther)
}

func (a *app) deleteItem(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !confirmed(w, r) {
		return
	}
	err := a.db.deleteItem(r.Context(), id)
	if isConstraint(err) {
		http.Error(w, "This item has linked events or relationships. Archive it to keep its history, or clear those links first.", http.StatusConflict)
		return
	}
	if err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/items", http.StatusSeeOther)
}

func (a *app) addRelationship(w http.ResponseWriter, r *http.Request) {
	sourceID, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	targetID, err := strconv.ParseInt(field(r, "target"), 10, 64)
	if err != nil || targetID < 1 || targetID == sourceID {
		http.Error(w, "Choose a different tracked item.", http.StatusUnprocessableEntity)
		return
	}
	kind := field(r, "kind")
	if err := validateText("Relationship type", kind, 80, true); err != nil {
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
		return
	}
	err = a.db.addRelationship(r.Context(), sourceID, targetID, kind)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, "Both items must exist and be active to add a relationship.", http.StatusConflict)
	case isConstraint(err):
		http.Error(w, "This relationship already exists.", http.StatusConflict)
	case err != nil:
		fail(w, err)
	default:
		http.Redirect(w, r, itemURL(sourceID)+"#relationships", http.StatusSeeOther)
	}
}

func (a *app) removeRelationship(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	relationshipID, err := strconv.ParseInt(r.PathValue("relationship"), 10, 64)
	if err != nil || relationshipID < 1 {
		http.NotFound(w, r)
		return
	}
	if err := a.db.removeRelationship(r.Context(), id, relationshipID); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, itemURL(id)+"#relationships", http.StatusSeeOther)
}

func (a *app) eventForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	data := page{View: "event-form", Title: "Log event"}
	if id != 0 {
		value, err := a.db.getEvent(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		data.Event = value
		data.ItemSelection = value.ItemID.Int64
		data.When = a.localTimestamp(value.OccurredAt)
		data.Title = "Edit event"
	} else if raw := r.URL.Query().Get("item"); raw != "" {
		itemID, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || itemID < 1 {
			http.NotFound(w, r)
			return
		}
		value, err := a.db.getItem(r.Context(), itemID)
		if err != nil {
			fail(w, err)
			return
		}
		if value.Archived {
			http.Error(w, "Restore this item before adding events to it.", http.StatusConflict)
			return
		}
		data.ItemSelection = itemID
	}
	a.renderEventForm(w, r, http.StatusOK, data)
}

func (a *app) renderEventForm(w http.ResponseWriter, r *http.Request, status int, data page) {
	var err error
	data.Items, err = a.db.items(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	if data.ItemSelection != 0 {
		data.ItemUnavailable = true
		for _, value := range data.Items {
			if value.ID == data.ItemSelection && (!value.Archived || value.ID == data.Event.ItemID.Int64) {
				data.ItemUnavailable = false
				break
			}
		}
	}
	data.Kinds, err = a.db.eventKinds(r.Context(), nil)
	if err != nil {
		fail(w, err)
		return
	}
	a.render(w, r, status, data)
}

const (
	careUndoCookie = "hjem-care-undo"
	careUndoTTL    = 10 * time.Minute
)

func (a *app) quickAdd(w http.ResponseWriter, r *http.Request) {
	// total_changes tracks this connection; data_version also sees commits from
	// other connections (including MCP). Refresh relative times every minute.
	if r.Header.Get("X-Care-Version") != "" {
		var local, external int64
		if err := a.db.QueryRowContext(r.Context(), `SELECT total_changes(), data_version FROM pragma_data_version`).Scan(&local, &external); err != nil {
			fail(w, err)
			return
		}
		version := fmt.Sprintf("%d:%d:%d", local, external, time.Now().Unix()/60)
		w.Header().Set("X-Care-Version", version)
		if r.Header.Get("X-Care-Version") == version {
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	data := page{CareUndone: r.URL.Query().Get("undone") == "1", ItemSelection: rememberedCareChild(r)}
	if query := r.URL.Query(); query.Has("child") {
		data.ItemSelection, _ = strconv.ParseInt(query.Get("child"), 10, 64)
	}
	if id, err := strconv.ParseInt(r.URL.Query().Get("saved"), 10, 64); err == nil && id > 0 {
		saved, err := a.db.getEvent(r.Context(), id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			fail(w, err)
			return
		}
		data.Event = saved
		if token := careUndoToken(r); saved.ID != 0 && token != "" {
			data.CanUndoCare, err = a.db.canUndoCare(r.Context(), id, token, time.Now().Unix())
			if err != nil {
				fail(w, err)
				return
			}
		}
	}
	a.renderQuickAdd(w, r, http.StatusOK, data)
}

func rememberedCareChild(r *http.Request) int64 {
	cookie, err := r.Cookie(quickAddItemCookie)
	if err != nil {
		return 0
	}
	id, _ := strconv.ParseInt(cookie.Value, 10, 64)
	return id
}

func careUndoToken(r *http.Request) string {
	cookie, err := r.Cookie(careUndoCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func setCareUndo(w http.ResponseWriter, r *http.Request, token string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: careUndoCookie, Value: token, Path: "/quick-add",
		MaxAge: maxAge, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil,
	})
}

func (a *app) undoCare(w http.ResponseWriter, r *http.Request) {
	if !parseForm(w, r) {
		return
	}
	selection := rememberedCareChild(r)
	child, childErr := strconv.ParseInt(field(r, "child"), 10, 64)
	if childErr == nil && child >= 0 {
		selection = child
	}
	id, parseErr := strconv.ParseInt(field(r, "event"), 10, 64)
	token := careUndoToken(r)
	err := sql.ErrNoRows
	if parseErr == nil && id > 0 && token != "" {
		err = a.db.undoCareEvent(r.Context(), id, token, time.Now().Unix())
	}
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.renderQuickAdd(w, r, http.StatusConflict, page{
			ItemSelection: selection, Error: "This care log can no longer be undone. It may have changed, expired, or already been removed.",
		})
	case err != nil:
		fail(w, err)
	default:
		setCareUndo(w, r, "", -1)
		location := "/quick-add?undone=1"
		if childErr == nil && child >= 0 {
			location += "&child=" + strconv.FormatInt(child, 10)
		}
		http.Redirect(w, r, location, http.StatusSeeOther)
	}
}

func (a *app) renderQuickAdd(w http.ResponseWriter, r *http.Request, status int, data page) {
	data.View = "quick-add"
	data.Title = "Children"
	data.Kinds = standardCareKinds
	now := time.Now().In(a.location)
	today := startOfDay(now)
	day := today
	if date := r.URL.Query().Get("date"); date != "" {
		selected, err := time.ParseInLocation(time.DateOnly, date, a.location)
		if err != nil || selected.Year() < 1 || selected.Format(time.DateOnly) != date || selected.After(today) {
			data.Error = "Choose a valid date on or before today."
			status = http.StatusBadRequest
		} else {
			day = selected
		}
	}
	next := day.AddDate(0, 0, 1)
	if previous := day.AddDate(0, 0, -1); previous.Year() >= 1 {
		data.CarePrevious = previous.Format(time.DateOnly)
	}
	data.CareToday = day.Equal(today)
	if !data.CareToday {
		data.CareNext = next.Format(time.DateOnly)
	}
	data.CareDate = day
	data.SummaryTime = now
	ctx := r.Context()
	from, until := day.Unix(), next.Unix()
	summaries, err := a.db.careSummaries(ctx, from, min(now.Unix(), until-1))
	if err != nil {
		fail(w, err)
		return
	}
	data.CareSummaries = summaries
	window := day.AddDate(0, 0, -29).Unix()
	history, err := a.db.careEventsForDay(ctx, window, until)
	if err != nil {
		fail(w, err)
		return
	}
	stretches, err := a.db.careStretchesForDay(ctx, window, until, now.Unix())
	if err != nil {
		fail(w, err)
		return
	}
	data.QuickButtons, err = a.db.quickButtons(ctx, 0)
	if err != nil {
		fail(w, err)
		return
	}
	current := summaries
	if !data.CareToday {
		current, err = a.db.careSummaries(ctx, today.Unix(), now.Unix())
		if err != nil {
			fail(w, err)
			return
		}
	}
	data.CareButtons = make(map[int64]careButtons)
	data.Insights = make(map[int64][]careDay)
	data.CareEvents = make(map[int64][]event)
	data.CareStretches = make(map[int64][]careStretch)
	items, err := a.db.items(ctx)
	if err != nil {
		fail(w, err)
		return
	}
	data.Items = items
	for _, child := range items {
		if child.Archived || !strings.EqualFold(child.Kind, childItemKind) {
			continue
		}
		id := child.ID
		buttons := buttonsForCare(data.QuickButtons[id], current[id].Sleep)
		buttons.Bottle, err = a.db.latestBottle(ctx, id, now.Unix())
		if err != nil {
			fail(w, err)
			return
		}
		data.CareButtons[id] = buttons
		data.Insights[id] = careDays(day, now.Unix(), history[id], stretches[id])
		for _, e := range history[id] {
			if e.OccurredAt >= from {
				data.CareEvents[id] = append(data.CareEvents[id], e)
			}
		}
		for _, s := range stretches[id] {
			if s.End <= from {
				continue
			}
			if s.Start < from {
				s.Start, s.StartedEarlier, s.Seconds = from, true, s.End-from
			}
			data.CareStretches[id] = append(data.CareStretches[id], s)
		}
	}
	growth, err := a.db.growthForChild(ctx, now.Unix())
	if err != nil {
		fail(w, err)
		return
	}
	data.Growth = growth
	a.render(w, r, status, data)
}

func careDayURL(date string, childID int64) string {
	query := make(url.Values)
	if date != "" {
		query.Set("date", date)
	}
	if childID > 0 {
		query.Set("child", strconv.FormatInt(childID, 10))
	}
	return (&url.URL{Path: "/quick-add", RawQuery: query.Encode()}).String()
}

func startOfDay(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
}

func activityAgo(now time.Time, epoch int64) string {
	minutes := (now.Unix() - epoch) / 60
	switch {
	case minutes < 1:
		return "just now"
	case minutes < 60:
		return fmt.Sprintf("%d min ago", minutes)
	case minutes < 24*60:
		return fmt.Sprintf("%d hr ago", minutes/60)
	default:
		return fmt.Sprintf("%d d ago", minutes/(24*60))
	}
}

func careDuration(seconds int64) string {
	minutes := seconds / 60
	hours, remainder := minutes/60, minutes%60
	switch {
	case minutes < 1:
		return "Under 1 min"
	case hours == 0:
		return fmt.Sprintf("%d min", minutes)
	case remainder == 0:
		return fmt.Sprintf("%d hr", hours)
	default:
		return fmt.Sprintf("%d hr %d min", hours, remainder)
	}
}

type feedingFields struct {
	Method, Amount, Unit, Side string
}

func (f feedingFields) reading() (string, error) {
	switch f.Method {
	case "bottle":
		if f.Amount == "" {
			return "Bottle", nil
		}
		unit := "mL"
		switch f.Unit {
		case "ml":
		case "oz":
			unit = "fl oz"
		default:
			return "", validationError("Choose mL or fl oz for the bottle amount.")
		}
		amount, err := strconv.ParseFloat(strings.ReplaceAll(f.Amount, ",", "."), 64)
		if len(f.Amount) > 12 || err != nil || amount <= 0 || strings.ContainsFunc(f.Amount, func(r rune) bool {
			return (r < '0' || r > '9') && r != '.' && r != ','
		}) {
			return "", validationError("Enter a positive bottle amount, or leave it blank.")
		}
		return "Bottle · " + strconv.FormatFloat(amount, 'f', -1, 64) + " " + unit, nil
	case "nursing":
		switch f.Side {
		case "Left", "Right", "Both":
			return "Nursing · " + f.Side, nil
		default:
			return "", validationError("Choose left, right, or both for nursing.")
		}
	default:
		return "", validationError("Choose bottle or nursing to log feeding details.")
	}
}

type measurementFields struct {
	Kind, Value, Unit, Extra string
}

// reading validates a growth measurement and returns its event kind and reading text.
func (m measurementFields) reading() (string, string, error) {
	allowed, ok := measurementUnits[m.Kind]
	if !ok {
		return "", "", validationError("Choose weight or height to log a measurement.")
	}
	if !slices.Contains(allowed, m.Unit) {
		return "", "", validationError("Choose " + strings.Join(allowed, " or ") + " for the " + m.Kind + " unit.")
	}
	amount, ok := measurementAmount(m.Value)
	if !ok || (amount == 0 && m.Extra == "") {
		return "", "", validationError("Enter a positive " + m.Kind + " value.")
	}
	reading := strconv.FormatFloat(amount, 'f', -1, 64) + " " + m.Unit
	if m.Extra != "" {
		minor := "oz"
		if m.Unit == "ft" {
			minor = "in"
		}
		if m.Unit != "lb" && m.Unit != "ft" {
			return "", "", validationError("Extra ounces require pounds; extra inches require feet.")
		}
		extra, ok := measurementAmount(m.Extra)
		if !ok || extra >= growthFactors[m.Unit] || amount != float64(int(amount)) {
			return "", "", validationError("Enter whole " + m.Unit + " and fewer than " +
				strconv.FormatFloat(growthFactors[m.Unit], 'f', 0, 64) + " " + minor + ".")
		}
		if amount == 0 && extra == 0 {
			return "", "", validationError("Enter a positive " + m.Kind + " value.")
		}
		reading += " " + strconv.FormatFloat(extra, 'f', -1, 64) + " " + minor
	}
	label := strings.ToUpper(m.Kind[:1]) + m.Kind[1:]
	return label, reading, nil
}

func measurementAmount(text string) (float64, bool) {
	amount, err := strconv.ParseFloat(strings.ReplaceAll(text, ",", "."), 64)
	return amount, len(text) <= 12 && err == nil && amount >= 0 && amount <= 1000 &&
		!strings.ContainsFunc(text, func(r rune) bool {
			return (r < '0' || r > '9') && r != '.' && r != ','
		})
}

func (a *app) saveEvent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	ctx := r.Context()
	quickAdd := r.URL.Path == "/quick-add"
	renderForm := a.renderEventForm
	if quickAdd {
		renderForm = a.renderQuickAdd
	}
	var previous event
	title := "Log event"
	if id != 0 {
		var err error
		previous, err = a.db.getEvent(ctx, id)
		if err != nil {
			fail(w, err)
			return
		}
		title = "Edit event"
	}
	data := page{
		View: "event-form", Title: title, When: field(r, "when"),
		Event: event{ID: id, ItemID: previous.ItemID, Kind: field(r, "kind"), Title: field(r, "title"),
			Notes: field(r, "notes"), Reading: field(r, "reading")},
		ReturnMaintenance: !quickAdd && id == 0 && field(r, "return") == "maintenance",
	}
	if data.ReturnMaintenance {
		data.Title = "Log maintenance"
	}
	if quickAdd {
		data.Feeding = feedingFields{
			Method: field(r, "feeding"), Amount: field(r, "bottle_amount"),
			Unit: field(r, "bottle_unit"), Side: field(r, "nursing_side"),
		}
		if kind := field(r, "measurement"); kind != "" {
			data.Measurement = measurementFields{
				Kind: kind, Value: field(r, kind+"_value"), Unit: field(r, kind+"_unit"), Extra: field(r, kind+"_extra"),
			}
		}
	}
	selection, err := strconv.ParseInt(field(r, "item"), 10, 64)
	if err != nil || selection < 0 || (quickAdd && selection == 0) {
		data.Error = "Choose a tracked item or Household only."
		if quickAdd {
			data.Error = "Choose a child."
		}
		renderForm(w, r, http.StatusUnprocessableEntity, data)
		return
	}
	data.ItemSelection = selection
	prompt := field(r, "prompt")
	if id == 0 && selection > 0 && (prompt != "" || (r.PostForm.Has("save_value") && data.Event.Reading == "")) {
		item, err := a.db.getItem(ctx, selection)
		if err != nil {
			fail(w, err)
			return
		}
		if item.Archived || (quickAdd && !strings.EqualFold(item.Kind, childItemKind)) {
			http.Error(w, "Choose an active item.", http.StatusConflict)
			return
		}
		data.View, data.Item, data.ValueCare = "quick-value", item, quickAdd
		status := http.StatusOK
		if prompt != "" {
			data.Event.Kind = prompt
		} else {
			data.Error = "Enter a value."
			status = http.StatusUnprocessableEntity
		}
		data.Title = data.Event.Kind
		a.render(w, r, status, data)
		return
	}
	draft := data.Event
	draft.ItemID = sql.NullInt64{Int64: selection, Valid: selection != 0}
	if previous.ID != 0 && data.When == a.localTimestamp(previous.OccurredAt) {
		draft.OccurredAt = previous.OccurredAt
	} else if data.When == "" && id == 0 {
		draft.OccurredAt = time.Now().Unix()
	} else {
		when, err := time.ParseInLocation(localTime, data.When, a.location)
		if err != nil || when.Format(localTime) != data.When || when.Year() < 1 {
			data.Error = "Enter a valid local date and time."
			renderForm(w, r, http.StatusUnprocessableEntity, data)
			return
		}
		draft.OccurredAt = when.Unix()
	}
	if quickAdd && field(r, "repeat_bottle") != "" {
		reading, err := a.db.repeatBottle(ctx, selection, field(r, "repeat_bottle"))
		if err != nil {
			var invalid validationError
			if !errors.As(err, &invalid) {
				fail(w, err)
				return
			}
			data.Error = err.Error()
			renderForm(w, r, http.StatusConflict, data)
			return
		}
		draft.Kind, draft.Reading = "Feeding", reading
	} else if data.Feeding.Method != "" {
		reading, err := data.Feeding.reading()
		if err != nil {
			data.Error = err.Error()
			renderForm(w, r, http.StatusUnprocessableEntity, data)
			return
		}
		draft.Kind, draft.Reading = "Feeding", reading
	}
	if data.Measurement.Kind != "" {
		kind, reading, err := data.Measurement.reading()
		if err != nil {
			data.Error = err.Error()
			renderForm(w, r, http.StatusUnprocessableEntity, data)
			return
		}
		draft.Kind, draft.Reading = kind, reading
	}
	var undoToken string
	if quickAdd {
		undoToken = rand.Text()
	}
	confirmedID, _ := strconv.ParseInt(field(r, "confirm_duplicate"), 10, 64)
	savedID, err := a.recordEvent(ctx, draft, undoToken, careUndoToken(r), confirmedID)
	var invalid validationError
	switch {
	case errors.Is(err, errDuplicateCare):
		data.DuplicateID, data.Duplicate = savedID, draft
		renderForm(w, r, http.StatusConflict, data)
	case errors.As(err, &invalid):
		data.Error = invalid.Error()
		renderForm(w, r, http.StatusUnprocessableEntity, data)
	case quickAdd && errors.Is(err, sql.ErrNoRows):
		data.Error = "Choose an active item with the Child type."
		renderForm(w, r, http.StatusConflict, data)
	case isConstraint(err):
		data.Error = "That item is archived or no longer exists. Choose an active item or Household only."
		renderForm(w, r, http.StatusConflict, data)
	case err != nil:
		fail(w, err)
	case quickAdd:
		setCareUndo(w, r, undoToken, int(careUndoTTL/time.Second))
		http.SetCookie(w, &http.Cookie{
			Name: quickAddItemCookie, Value: strconv.FormatInt(selection, 10), Path: "/quick-add",
			MaxAge: 60 * 60 * 24 * 365, HttpOnly: true, SameSite: http.SameSiteLaxMode,
			Secure: r.TLS != nil,
		})
		http.Redirect(w, r, "/quick-add?saved="+strconv.FormatInt(savedID, 10), http.StatusSeeOther)
	case data.ReturnMaintenance:
		http.Redirect(w, r, "/maintenance", http.StatusSeeOther)
	default:
		http.Redirect(w, r, itemURL(selection), http.StatusSeeOther)
	}
}

type validationError string

func (err validationError) Error() string { return string(err) }

// recordEvent is the validation and persistence path for an event draft.
func (a *app) recordEvent(ctx context.Context, draft event, undoToken, previousToken string, confirmedID int64) (int64, error) {
	if err := validateEvent(draft); err != nil {
		return 0, err
	}
	if undoToken != "" {
		now := time.Now()
		return a.db.saveCareEvent(ctx, draft, previousToken, undoToken, now.Unix(), now.Add(careUndoTTL).Unix(), confirmedID)
	}
	return a.db.saveEvent(ctx, draft, false)
}

func validateEvent(draft event) error {
	for _, input := range []struct {
		label, text string
		limit       int
		required    bool
	}{
		{"Event type", draft.Kind, 80, true},
		{"Title", draft.Title, 160, false},
		{"Notes", draft.Notes, 4000, false},
		{"Reading", draft.Reading, 100, false},
	} {
		if err := validateText(input.label, input.text, input.limit, input.required); err != nil {
			return err
		}
	}
	return nil
}

func (a *app) localTimestamp(epoch int64) string {
	return time.Unix(epoch, 0).In(a.location).Format(localTime)
}

func (a *app) deleteEvent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !confirmed(w, r) {
		return
	}
	value, err := a.db.getEvent(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	if err := a.db.deleteEvent(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, itemURL(value.ItemID.Int64), http.StatusSeeOther)
}

func confirmed(w http.ResponseWriter, r *http.Request) bool {
	if !parseForm(w, r) {
		return false
	}
	if field(r, "confirm") != "yes" {
		http.Error(w, "Confirm deletion first.", http.StatusBadRequest)
		return false
	}
	return true
}

func field(r *http.Request, key string) string {
	return strings.TrimSpace(r.PostForm.Get(key))
}

func validateText(label, text string, limit int, required bool) error {
	if required && strings.TrimSpace(text) == "" {
		return validationError(label + " is required.")
	}
	if !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n'
	}) {
		return validationError(label + " contains invalid characters.")
	}
	if utf8.RuneCountInString(text) > limit {
		return validationError(fmt.Sprintf("%s must be %d characters or fewer.", label, limit))
	}
	return nil
}

func itemURL(id int64) string {
	if id == 0 {
		return "/"
	}
	return "/items/" + strconv.FormatInt(id, 10)
}
