package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var errDuplicateCare = errors.New("possible duplicate care entry")

var standardCareKinds = []string{"Feeding", "Wet diaper", "Dirty diaper", "Wet + dirty diaper", "Sleep started", "Woke up", "Bath"}

type quickButtons struct {
	Kinds  []string
	Ask    map[string]bool
	Hidden map[string]bool
}

func (db *store) quickButtons(ctx context.Context, itemID int64) (map[int64]quickButtons, error) {
	rows, err := db.QueryContext(ctx, `SELECT b.item_id, b.kind, b.ask_value, b.hidden FROM (
		SELECT item_id, kind, ask_value, position, 0 AS hidden FROM quick_buttons
		UNION ALL
		SELECT item_id, kind, 0, 0, 1 FROM hidden_quick_buttons
		) b
		JOIN items i ON i.id = b.item_id WHERE i.archived = 0 AND
		(b.item_id = ? OR (? = 0 AND i.kind = 'Child' COLLATE NOCASE))
		ORDER BY b.item_id, b.position`, itemID, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	buttons := make(map[int64]quickButtons)
	for rows.Next() {
		var id int64
		var kind string
		var ask, hidden bool
		if err := rows.Scan(&id, &kind, &ask, &hidden); err != nil {
			return nil, err
		}
		set := buttons[id]
		if hidden {
			if set.Hidden == nil {
				set.Hidden = make(map[string]bool)
			}
			set.Hidden[strings.ToLower(kind)] = true
		} else {
			set.Kinds = append(set.Kinds, kind)
			if set.Ask == nil {
				set.Ask = make(map[string]bool)
			}
			set.Ask[kind] = ask
		}
		buttons[id] = set
	}
	return buttons, rows.Err()
}

func (a *app) quickButtonVisibility(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	kind := field(r, "remove")
	restore := field(r, "restore") == "all"
	if !restore && validateText("Event type", kind, 80, true) != nil {
		http.Error(w, "Choose a valid button.", http.StatusUnprocessableEntity)
		return
	}
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	if restore {
		_, err = tx.ExecContext(ctx, `DELETE FROM hidden_quick_buttons WHERE item_id = ?
			AND EXISTS (SELECT 1 FROM items WHERE id = ? AND archived = 0)`, id, id)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO hidden_quick_buttons(item_id, kind)
			SELECT id, ? FROM items WHERE id = ? AND archived = 0
			ON CONFLICT DO NOTHING`, kind, id)
		if err == nil {
			_, err = tx.ExecContext(ctx, `DELETE FROM quick_buttons WHERE item_id = ? AND kind = ?
				AND EXISTS (SELECT 1 FROM items WHERE id = ? AND archived = 0)`, id, kind, id)
		}
	}
	if err != nil {
		fail(w, err)
		return
	}
	if err := tx.Commit(); err != nil {
		fail(w, err)
		return
	}
	http.Redirect(w, r, itemURL(id)+"#quick-log-heading", http.StatusSeeOther)
}

func (a *app) saveQuickButtons(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok || !parseForm(w, r) {
		return
	}
	var kinds []string
	seen := make(map[string]bool)
	ask := make(map[string]bool)
	lines := r.PostForm["buttons"]
	if len(lines) == 1 {
		// Older open pages submit one multiline field.
		lines = strings.Split(lines[0], "\n")
	}
	for i, line := range lines {
		kind := strings.TrimSpace(line)
		key := strings.ToLower(kind)
		if kind == "" || seen[key] {
			continue
		}
		if err := validateText("Event type", kind, 80, true); err != nil {
			http.Error(w, err.Error(), http.StatusUnprocessableEntity)
			return
		}
		seen[key] = true
		ask[kind] = r.PostForm.Has("ask_" + strconv.Itoa(i))
		kinds = append(kinds, kind)
	}
	if len(kinds) > 12 {
		http.Error(w, "Choose up to 12 quick-log buttons.", http.StatusUnprocessableEntity)
		return
	}
	ctx := r.Context()
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		fail(w, err)
		return
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM quick_buttons WHERE item_id = ?`, id); err != nil {
		fail(w, err)
		return
	}
	var itemKind string
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM items WHERE id = ? AND archived = 0`, id).Scan(&itemKind); err != nil {
		fail(w, err)
		return
	}
	for n, kind := range kinds {
		if _, err := tx.ExecContext(ctx, `DELETE FROM hidden_quick_buttons WHERE item_id = ? AND kind = ?`, id, kind); err != nil {
			fail(w, err)
			return
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO quick_buttons(item_id, position, kind, ask_value) VALUES (?, ?, ?, ?)`, id, n, kind, ask[kind]); err != nil {
			fail(w, err)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		fail(w, err)
		return
	}
	destination := itemURL(id) + "#quick-log-heading"
	if field(r, "return") == "care" && !a.hideChildren && strings.EqualFold(itemKind, childItemKind) {
		destination = careDayURL("", id)
	}
	http.Redirect(w, r, destination, http.StatusSeeOther)
}

type careButtons struct {
	Main, More []string
	Bottle     event
}

func buttonsForCare(set quickButtons, state *careSleep) careButtons {
	var buttons careButtons
	custom := set.Kinds
	chosen := make(map[string]bool)
	if len(custom) == 0 {
		custom = standardCareKinds
	}
	for _, kind := range custom {
		key := strings.ToLower(kind)
		if state != nil && !set.Ask[kind] && (key == "sleep started" || key == "woke up") {
			kind = "Sleep started"
			if state.Asleep {
				kind = "Woke up"
			}
			key = strings.ToLower(kind)
		}
		if chosen[key] || (len(set.Kinds) == 0 && set.Hidden[key]) {
			continue
		}
		buttons.Main = append(buttons.Main, kind)
		chosen[key] = true
	}
	for _, kind := range standardCareKinds {
		if !chosen[strings.ToLower(kind)] {
			buttons.More = append(buttons.More, kind)
		}
	}
	return buttons
}

// Use the exact bottle displayed by the button, even if another caregiver logs
// a new feeding between rendering the page and tapping Repeat.
func (db *store) repeatBottle(ctx context.Context, childID int64, source string) (string, error) {
	id, displayed, _ := strings.Cut(source, ":")
	eventID, _ := strconv.ParseInt(id, 10, 64)
	value, err := db.getEvent(ctx, eventID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if value.ItemID.Int64 != childID || !strings.EqualFold(value.Kind, "Feeding") ||
		value.Reading != displayed || bottleML(value.Reading) == 0 {
		return "", validationError("That bottle is no longer available. Check the child and amount.")
	}
	return value.Reading, nil
}

const mlPerFluidOunce = 29.5735295625

func bottleML(reading string) float64 {
	text, ok := strings.CutPrefix(reading, "Bottle · ")
	if !ok {
		return 0
	}
	amount, unit, _ := strings.Cut(text, " ")
	f := feedingFields{Method: "bottle", Amount: amount}
	switch unit {
	case "mL":
		f.Unit = "ml"
	case "fl oz":
		f.Unit = "oz"
	default:
		return 0
	}
	if _, err := f.reading(); err != nil {
		return 0
	}
	value, _ := strconv.ParseFloat(strings.ReplaceAll(amount, ",", "."), 64)
	if f.Unit == "oz" {
		return value * mlPerFluidOunce
	}
	return value
}

func (db *store) latestBottle(ctx context.Context, childID, now int64) (event, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, reading FROM events
		WHERE item_id = ? AND kind = 'Feeding' COLLATE NOCASE
		AND reading LIKE 'Bottle · %' AND occurred_at <= ?
		ORDER BY occurred_at DESC, id DESC`, childID, now)
	if err != nil {
		return event{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var value event
		if err := rows.Scan(&value.ID, &value.Reading); err != nil {
			return event{}, err
		}
		if bottleML(value.Reading) > 0 {
			return value, nil
		}
	}
	return event{}, rows.Err()
}

type careDay struct {
	Date                       time.Time
	Feeds, Changes, Wet, Dirty int
	Volume                     float64
	Sleep, Longest             int64
}

func (d careDay) BottleTotal() string {
	if d.Volume == 0 {
		return "—"
	}
	return fmt.Sprintf("%.1f fl oz · %.0f mL", d.Volume/mlPerFluidOunce, d.Volume)
}

func (d careDay) SleepTotal() string {
	if d.Sleep == 0 {
		return "—"
	}
	return careDuration(d.Sleep)
}

// Split sleep at local midnight, including on 23- and 25-hour days.
func careDays(day time.Time, now int64, events []event, stretches []careStretch) []careDay {
	days := make([]careDay, 30)
	byDate := make(map[int64]*careDay)
	for i := range days {
		d := &days[i]
		d.Date = day.AddDate(0, 0, -i)
		byDate[d.Date.Unix()] = d
	}
	for _, e := range events {
		d := byDate[startOfDay(time.Unix(e.OccurredAt, 0).In(day.Location())).Unix()]
		if d == nil || e.OccurredAt > now {
			continue
		}
		switch strings.ToLower(e.Kind) {
		case "feeding":
			d.Feeds++
			d.Volume += bottleML(e.Reading)
		case "wet diaper":
			d.Changes++
			d.Wet++
		case "dirty diaper":
			d.Changes++
			d.Dirty++
		case "wet + dirty diaper":
			d.Changes++
			d.Wet++
			d.Dirty++
		}
	}
	for _, s := range stretches {
		if !s.Asleep {
			continue
		}
		for start := s.Start; start < s.End; {
			date := startOfDay(time.Unix(start, 0).In(day.Location()))
			end := min(s.End, date.AddDate(0, 0, 1).Unix())
			if d := byDate[date.Unix()]; d != nil {
				d.Sleep += end - start
				d.Longest = max(d.Longest, end-start)
			}
			start = end
		}
	}
	return days
}
