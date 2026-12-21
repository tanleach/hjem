package main

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type maintenanceReminder struct {
	ID, ItemID     int64
	ItemName, Kind string
	Period         int
	Unit           string
	LastAt         sql.NullInt64
}

func (r maintenanceReminder) Interval() string {
	unit := r.Unit
	if r.Period == 1 {
		unit = strings.TrimSuffix(unit, "s")
	}
	return fmt.Sprintf("Every %d %s", r.Period, unit)
}

type maintenanceStatus struct {
	maintenanceReminder
	Due   time.Time
	Label string
	order int
}

func scheduleStatus(r maintenanceReminder, now time.Time) maintenanceStatus {
	status := maintenanceStatus{maintenanceReminder: r, Label: "Not logged yet", order: 2}
	if !r.LastAt.Valid {
		return status
	}

	last := startOfDay(time.Unix(r.LastAt.Int64, 0).In(now.Location()))
	switch r.Unit {
	case "months":
		// Keep the day of the month where possible, otherwise use its last day.
		first := time.Date(last.Year(), last.Month()+time.Month(r.Period), 1, 0, 0, 0, 0, last.Location())
		lastDay := first.AddDate(0, 1, -1).Day()
		status.Due = first.AddDate(0, 0, min(last.Day(), lastDay)-1)
	case "weeks":
		status.Due = last.AddDate(0, 0, 7*r.Period)
	default:
		status.Due = last.AddDate(0, 0, r.Period)
	}

	today := startOfDay(now)
	switch {
	case status.Due.Before(today):
		status.Label, status.order = "Overdue", 0
	case status.Due.Equal(today):
		status.Label, status.order = "Due today", 1
	default:
		status.Label, status.order = "Upcoming", 3
	}
	return status
}

func (a *app) maintenance(w http.ResponseWriter, r *http.Request) {
	reminders, err := a.maintenanceStatuses(r.Context(), time.Now().In(a.location))
	if err != nil {
		fail(w, err)
		return
	}
	a.render(w, r, http.StatusOK, page{View: "maintenance", Title: "Maintenance", Reminders: reminders})
}

func (a *app) maintenanceStatuses(ctx context.Context, now time.Time) ([]maintenanceStatus, error) {
	values, err := a.db.maintenanceReminders(ctx, now.Unix())
	if err != nil {
		return nil, err
	}
	reminders := make([]maintenanceStatus, 0, len(values))
	for _, value := range values {
		reminders = append(reminders, scheduleStatus(value, now))
	}
	slices.SortStableFunc(reminders, func(first, second maintenanceStatus) int {
		return cmp.Or(cmp.Compare(first.order, second.order), first.Due.Compare(second.Due))
	})
	return reminders, nil
}

func (a *app) maintenanceForm(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	value := maintenanceReminder{Unit: "months"}
	if id != 0 {
		var err error
		value, err = a.db.getMaintenanceReminder(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
	} else {
		value.ItemID, _ = strconv.ParseInt(r.URL.Query().Get("item"), 10, 64)
	}
	a.renderMaintenanceForm(w, r, http.StatusOK, value, "")
}

func (a *app) renderMaintenanceForm(w http.ResponseWriter, r *http.Request, status int, value maintenanceReminder, message string) {
	title := "Add maintenance reminder"
	if value.ID != 0 {
		title = "Edit maintenance reminder"
	}
	kinds, err := a.db.eventKinds(r.Context(), nil)
	if err != nil {
		fail(w, err)
		return
	}
	a.render(w, r, status, page{
		View: "maintenance-form", Title: title, Error: message, Reminder: value, Kinds: kinds,
	})
}

func (a *app) saveMaintenance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	value := maintenanceReminder{ID: id, Kind: field(r, "kind"), Unit: field(r, "unit")}
	value.ItemID, _ = strconv.ParseInt(field(r, "item"), 10, 64)
	value.Period, _ = strconv.Atoi(field(r, "period"))
	if value.ItemID < 1 {
		a.renderMaintenanceForm(w, r, http.StatusUnprocessableEntity, value, "Choose an active tracked item.")
		return
	}
	if err := validateText("Event type", value.Kind, 80, true); err != nil {
		a.renderMaintenanceForm(w, r, http.StatusUnprocessableEntity, value, err.Error())
		return
	}
	if value.Period < 1 || value.Period > 365 || (value.Unit != "days" && value.Unit != "weeks" && value.Unit != "months") {
		a.renderMaintenanceForm(w, r, http.StatusUnprocessableEntity, value, "Choose an interval of 1 to 365 days, weeks, or months.")
		return
	}
	err := a.db.saveMaintenanceReminder(r.Context(), value)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		a.renderMaintenanceForm(w, r, http.StatusConflict, value, "The reminder or item is no longer available. Choose an active tracked item.")
	case isConstraint(err):
		a.renderMaintenanceForm(w, r, http.StatusConflict, value, "A reminder for that item and event type already exists.")
	case err != nil:
		fail(w, err)
	default:
		http.Redirect(w, r, "/maintenance", http.StatusSeeOther)
	}
}

func (a *app) maintenanceLog(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	reminder, err := a.db.getMaintenanceReminder(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	a.renderEventForm(w, r, http.StatusOK, page{
		View: "event-form", Title: "Log maintenance", Event: event{Kind: reminder.Kind},
		ItemSelection: reminder.ItemID, ReturnMaintenance: true,
	})
}

func (a *app) deleteMaintenance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !confirmed(w, r) {
		return
	}
	if err := a.db.deleteMaintenanceReminder(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, "/maintenance", http.StatusSeeOther)
}
