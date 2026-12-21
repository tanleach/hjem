package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMaintenanceRemindersFollowEventHistory(t *testing.T) {
	db, err := openStore(filepath.Join(t.TempDir(), "hjem.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	furnace, err := db.saveItem(ctx, item{Name: "Furnace", Kind: "HVAC"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.saveItem(ctx, item{Name: "Other furnace", Kind: "HVAC"})
	if err != nil {
		t.Fatal(err)
	}
	itemID := strconv.FormatInt(furnace, 10)
	handler := newApp(db, time.UTC).routes()
	request := func(method, path string, fields url.Values, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(fields.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, response.Code, status, response.Body)
		}
		return response
	}

	form := request("GET", "/maintenance/new?item="+itemID, nil, http.StatusOK)
	if !strings.Contains(form.Body.String(), `value="`+itemID+`" selected`) {
		t.Fatal("the reminder form did not preselect the item")
	}
	schedule := url.Values{"item": {itemID}, "kind": {"Filter change"}, "period": {"1"}, "unit": {"months"}}
	request("POST", "/maintenance", schedule, http.StatusSeeOther)
	schedule.Set("kind", "filter change")
	request("POST", "/maintenance", schedule, http.StatusConflict)
	overview := request("GET", "/maintenance", nil, http.StatusOK)
	if body := overview.Body.String(); !strings.Contains(body, "Not logged yet") || strings.Contains(body, "Due <time") {
		t.Fatalf("expected no due date before the first completion: %s", body)
	}

	var appliedID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM maintenance_reminders`).Scan(&appliedID); err != nil {
		t.Fatal(err)
	}
	reminderURL := "/maintenance/" + strconv.FormatInt(appliedID, 10)
	logForm := request("GET", reminderURL+"/log", nil, http.StatusOK)
	if body := logForm.Body.String(); !strings.Contains(body, `name="kind" value="Filter change"`) ||
		!strings.Contains(body, `value="`+itemID+`" selected`) || !strings.Contains(body, `name="return" value="maintenance"`) {
		t.Fatalf("completion form was not prefilled: %s", body)
	}
	log := func(target, kind, when string) {
		fields := url.Values{"item": {target}, "kind": {kind}, "when": {when}, "return": {"maintenance"}}
		response := request("POST", "/events", fields, http.StatusSeeOther)
		if response.Header().Get("Location") != "/maintenance" {
			t.Fatalf("logging a completion should return to the reminders: %s", response.Header().Get("Location"))
		}
	}
	log(itemID, "filter change", "2024-01-31T23:15")
	log(itemID, "Filter change", "2024-01-10T09:00") // Entered later, but happened earlier.
	log(strconv.FormatInt(other, 10), "Filter change", "2024-02-15T09:00")
	log(itemID, "Inspection", "2024-02-16T09:00")
	log(itemID, "Filter change", time.Now().UTC().AddDate(1, 0, 0).Format(localTime))

	overview = request("GET", "/maintenance", nil, http.StatusOK)
	if body := overview.Body.String(); !strings.Contains(body, `Due <time datetime="2024-02-29">`) ||
		!strings.Contains(body, "Overdue") {
		t.Fatalf("incorrect due date for the latest matching past event: %s", body)
	}
	home := request("GET", "/", nil, http.StatusOK)
	if body := home.Body.String(); !strings.Contains(body, "Maintenance due soon") ||
		!strings.Contains(body, `href="`+reminderURL+`/log"`) || !strings.Contains(body, "Overdue") {
		t.Fatal("the home page did not show the overdue reminder and its completion link")
	}

	schedule.Set("period", "2")
	schedule.Set("unit", "weeks")
	request("POST", reminderURL, schedule, http.StatusSeeOther)
	overview = request("GET", "/maintenance", nil, http.StatusOK)
	if !strings.Contains(overview.Body.String(), `Due <time datetime="2024-02-14">`) {
		t.Fatalf("updated interval did not change the due date: %s", overview.Body)
	}

	request("POST", "/items/"+itemID+"/archive", url.Values{"action": {"archive"}}, http.StatusSeeOther)
	request("GET", reminderURL+"/log", nil, http.StatusNotFound)
	overview = request("GET", "/maintenance", nil, http.StatusOK)
	if strings.Contains(overview.Body.String(), "Log completion") {
		t.Fatal("an archived item still has a reminder on the maintenance page")
	}
	request("POST", "/items/"+itemID+"/archive", url.Values{"action": {"restore"}}, http.StatusSeeOther)
	overview = request("GET", "/maintenance", nil, http.StatusOK)
	if !strings.Contains(overview.Body.String(), "Log completion") {
		t.Fatal("restoring the item should restore its reminder")
	}
	request("POST", reminderURL+"/delete", url.Values{"confirm": {"yes"}}, http.StatusSeeOther)
	var events int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&events); err != nil || events != 5 {
		t.Fatalf("reminder removal should preserve all event history: %d, %v", events, err)
	}
}

func TestMaintenanceDueDateUsesLocalCalendar(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	last := time.Date(2024, time.March, 9, 23, 30, 0, 0, loc)
	reminder := maintenanceReminder{Period: 1, Unit: "days"}
	reminder.LastAt.Int64, reminder.LastAt.Valid = last.Unix(), true
	for _, tc := range []struct {
		day   int
		label string
	}{
		{9, "Upcoming"},
		{10, "Due today"},
		{11, "Overdue"},
	} {
		status := scheduleStatus(reminder, time.Date(2024, time.March, tc.day, 23, 45, 0, 0, loc))
		if status.Label != tc.label || status.Due.Format(time.DateOnly) != "2024-03-10" {
			t.Fatalf("Mar %d: got %s due %s, want %s due Mar 10", tc.day, status.Label, status.Due, tc.label)
		}
	}
}
