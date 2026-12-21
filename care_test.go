package main

import (
	"database/sql"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestCareInsightsSplitDays(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 3, 8, 0, 0, 0, 0, location)
	end := day.AddDate(0, 0, 1).Unix()
	events := []event{
		{Kind: "Feeding", Reading: "Bottle · 30 mL", OccurredAt: day.Unix()},
		{Kind: "Feeding", Reading: "Bottle · 1 fl oz", OccurredAt: day.Unix() + 1},
		{Kind: "Feeding", Reading: "Nursing · Left", OccurredAt: day.Unix() + 2},
		{Kind: "Wet + dirty diaper", OccurredAt: day.Unix() + 3},
		{Kind: "Dirty diaper", OccurredAt: day.Unix() + 4},
		{Kind: "Wet diaper", OccurredAt: day.Unix() - 1},
		{Kind: "Feeding", OccurredAt: end},
	}
	days := careDays(day, end-1, events, []careStretch{
		{Start: day.Unix() - 1800, End: day.Unix() + 3600, Asleep: true},
		{Start: day.Unix() + 3600, End: day.Unix() + 7200},
		{Start: day.Unix() + 7200, End: end, Asleep: true},
	})
	if len(days) != 30 || days[0].Feeds != 3 || days[0].BottleTotal() != "2.0 fl oz · 60 mL" ||
		days[0].Changes != 2 || days[0].Wet != 1 || days[0].Dirty != 2 ||
		days[0].Sleep != 22*3600 || days[0].Longest != 21*3600 ||
		days[1].Sleep != 1800 || days[1].Wet != 1 {
		t.Fatalf("care day totals: %+v", days[:2])
	}
}

func TestCareShortcutsAndRefresh(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hjem.db")
	db, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, value := range []item{{Name: "Sam", Kind: "Child"}, {Name: "Taylor", Kind: "Child"}, {Name: "Car", Kind: "Vehicle"}} {
		if _, err := db.saveItem(t.Context(), value); err != nil {
			t.Fatal(err)
		}
	}
	handler := newApp(db, time.UTC).routes()
	post := func(path string, fields url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(fields.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s: got %d, want %d", path, w.Code, status)
		}
		return w
	}
	get := func(path, version string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("X-Care-Version", version)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	post("/items/3/buttons", url.Values{"buttons": {"Oil change\nTire rotation\noil change"}}, 303)
	car := get("/items/3", "").Body.String()
	if strings.Count(car, `name="kind" value="Oil change"`) != 1 || !strings.Contains(car, `value="Tire rotation"`) {
		t.Fatal("missing vehicle buttons")
	}
	post("/items/3/buttons", url.Values{"buttons": {"Oil change", "", "Log mileage"}, "ask_2": {"on"}}, 303)
	car = get("/items/3", "").Body.String()
	_, shortcuts, foundShortcuts := strings.Cut(car, `id="quick-shortcuts"`)
	row, _, _ := strings.Cut(shortcuts, "</form>")
	if !foundShortcuts || strings.Contains(row, `name="remove"`) || !strings.Contains(car, `id="remove-shortcut"`) {
		t.Fatal("removal should be separate from one-tap logging")
	}
	for _, want := range []string{`name="kind" value="Oil change"`, `name="prompt" value="Log mileage"`, `name="ask_1" checked`} {
		if !strings.Contains(car, want) {
			t.Fatalf("missing shortcut setting %s", want)
		}
	}
	form := post("/events", url.Values{"item": {"3"}, "prompt": {"Log mileage"}}, 200).Body.String()
	for _, want := range []string{`name="reading"`, `name="kind" value="Log mileage"`, `name="item" value="3"`, `href="/items/3#quick-log-heading">Cancel`} {
		if !strings.Contains(form, want) {
			t.Fatalf("missing mileage field %s", want)
		}
	}
	entry := url.Values{"item": {"3"}, "kind": {"Log mileage"}, "reading": {"  "}, "notes": {"Fill-up"}, "save_value": {"1"}}
	post("/events", entry, 422)
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM events`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("prompt or empty reading created an event: %d (%v)", count, err)
	}
	entry.Set("reading", "42,100 mi")
	post("/events", entry, 303)
	car = get("/items/3", "").Body.String()
	if !strings.Contains(car, "42,100 mi") || !strings.Contains(car, "Fill-up") {
		t.Fatal("missing mileage reading or notes")
	}
	const visibility = "/items/3/buttons/visibility"
	post(visibility, url.Values{"remove": {"Oil change"}}, 303)
	car = get("/items/3", "").Body.String()
	if strings.Contains(car, `name="kind" value="Oil change"`) || !strings.Contains(car, `name="prompt" value="Log mileage"`) {
		t.Fatal("removing a shortcut changed the remaining prompt")
	}
	post(visibility, url.Values{"remove": {"Log mileage"}}, 303)
	car = get("/items/3", "").Body.String()
	if strings.Contains(car, `name="remove"`) || !strings.Contains(car, "42,100 mi") || !strings.Contains(car, "Restore hidden suggestions") {
		t.Fatal("last custom shortcut resurfaced or mileage history lost")
	}
	post(visibility, url.Values{"restore": {"all"}}, 303)
	if !strings.Contains(get("/items/3", "").Body.String(), `name="remove" value="Log mileage"`) {
		t.Fatal("automatic shortcut not restored")
	}
	post(visibility, url.Values{"remove": {"Log mileage"}}, 303)
	post("/events", url.Values{"item": {"3"}, "kind": {"Log mileage"}, "reading": {"42,200 mi"}}, 303)
	car = get("/items/3", "").Body.String()
	if strings.Contains(car, `name="remove"`) || !strings.Contains(car, "42,200 mi") {
		t.Fatal("hidden suggestion resurfaced after a new entry")
	}
	post("/items/3/buttons", url.Values{"buttons": {"Log mileage"}, "ask_0": {"on"}}, 303)
	car = get("/items/3", "").Body.String()
	if !strings.Contains(car, `name="prompt" value="Log mileage"`) || strings.Contains(car, "Restore hidden suggestions") {
		t.Fatal("re-adding a custom shortcut should clear its exclusion")
	}
	post("/items/1/buttons", url.Values{"buttons": {"Temperature"}, "ask_0": {"on"}}, 303)
	if !strings.Contains(get("/quick-add?child=1", "").Body.String(), `name="prompt" value="Temperature"`) {
		t.Fatal("missing child value shortcut")
	}
	careForm := post("/quick-add", url.Values{"item": {"1"}, "prompt": {"Temperature"}, "when": {"2025-01-01T09:00"}}, 200).Body.String()
	if !strings.Contains(careForm, `action="/quick-add"`) || !strings.Contains(careForm, `name="when" value="2025-01-01T09:00"`) {
		t.Fatal("value prompt lost care destination or time")
	}
	post("/items/1/buttons", url.Values{"buttons": {"Tummy time\nFeeding\nSleep started\nWoke up"}, "return": {"care"}}, 303)
	const pathCare = "/quick-add?child=1"
	first := get(pathCare, "initial")
	version := first.Header().Get("X-Care-Version")
	if first.Code != 200 || version == "" || !strings.Contains(first.Header().Get("Content-Security-Policy"), "connect-src 'self'") {
		t.Fatal("missing version or live update permission")
	}
	if unchanged := get(pathCare, version); unchanged.Code != http.StatusNoContent && unchanged.Header().Get("X-Care-Version") == version {
		t.Fatal("unchanged page should skip rendering")
	}
	other, err := connect(path, "rw")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	_, err = (&store{other}).saveEvent(t.Context(), event{
		Kind: "Sleep started", ItemID: sql.NullInt64{Int64: 1, Valid: true}, OccurredAt: time.Now().Unix() - 90,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	updated := get(pathCare, version)
	_, controls, found := strings.Cut(updated.Body.String(), `data-care-buttons="1">`)
	main, _, _ := strings.Cut(controls, "</div>")
	if updated.Code != 200 || !found || !strings.Contains(main, "Woke up") || strings.Contains(main, "Sleep started") ||
		!strings.Contains(main, "Tummy time") || strings.Contains(updated.Body.String(), "Tire rotation") {
		t.Fatal("wrong per-child controls after external sleep event")
	}
	post("/quick-add", url.Values{"item": {"1"}, "kind": {"Tummy time"}}, 303)
	post("/items/1/buttons", url.Values{"buttons": {""}}, 303)
	after := get(pathCare, updated.Header().Get("X-Care-Version"))
	if after.Code != 200 || strings.Contains(after.Body.String(), `value="Tummy time"`) ||
		!strings.Contains(after.Body.String(), `aria-label="Edit event: Tummy time`) {
		t.Fatal("resetting buttons should keep past care logs")
	}
	bottle := post("/quick-add", url.Values{"item": {"1"}, "feeding": {"bottle"}, "bottle_amount": {"2.5"}, "bottle_unit": {"oz"}, "when": {"2024-03-01T10:00"}}, 303)
	id := strings.TrimPrefix(bottle.Header().Get("Location"), "/quick-add?saved=")
	if !strings.Contains(get(pathCare, "").Body.String(), "Repeat Bottle · 2.5 fl oz") {
		t.Fatal("missing repeat bottle shortcut")
	}
	source := id + ":Bottle · 2.5 fl oz"
	post("/quick-add", url.Values{"item": {"2"}, "repeat_bottle": {source}}, 409)
	post("/quick-add", url.Values{"item": {"1"}, "repeat_bottle": {id + ":Bottle · 3 fl oz"}}, 409)
	repeat := url.Values{"item": {"1"}, "repeat_bottle": {source}}
	repeated := post("/quick-add", repeat, 303)
	repeatedID := strings.TrimPrefix(repeated.Header().Get("Location"), "/quick-add?saved=")
	warning := post("/quick-add", repeat, 409)
	if body := html.UnescapeString(warning.Body.String()); !strings.Contains(body, "Log anyway") ||
		!strings.Contains(body, "Cancel") || !strings.Contains(body, "2.5 fl oz") {
		t.Fatal("missing duplicate warning")
	}
	checkCount := func(want int) {
		t.Helper()
		var count int
		if err := db.QueryRow(`SELECT COUNT(*) FROM events WHERE reading = 'Bottle · 2.5 fl oz'`).Scan(&count); err != nil || count != want {
			t.Fatalf("got %d bottles, want %d (%v)", count, want, err)
		}
	}
	get(pathCare, "")
	checkCount(2)
	repeat.Set("confirm_duplicate", repeatedID)
	confirmed := post("/quick-add", repeat, 303)
	checkCount(3)
	post("/quick-add", repeat, 409)
	checkCount(3)
	if _, err := strconv.Atoi(strings.TrimPrefix(confirmed.Header().Get("Location"), "/quick-add?saved=")); err != nil {
		t.Fatal(err)
	}
}
