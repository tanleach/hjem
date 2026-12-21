package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

const schema = `
CREATE TABLE IF NOT EXISTS items (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL,
	kind TEXT NOT NULL,
	notes TEXT NOT NULL,
	archived INTEGER NOT NULL DEFAULT 0 CHECK (archived IN (0, 1))
);
CREATE TABLE IF NOT EXISTS events (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	item_id INTEGER REFERENCES items(id) ON DELETE RESTRICT,
	kind TEXT NOT NULL,
	occurred_at INTEGER NOT NULL,
	title TEXT NOT NULL,
	notes TEXT NOT NULL,
	reading TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS events_timeline ON events(occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS events_item_timeline ON events(item_id, occurred_at DESC, id DESC);

CREATE TRIGGER IF NOT EXISTS events_active_item_insert
BEFORE INSERT ON events
WHEN EXISTS (SELECT 1 FROM items WHERE id = NEW.item_id AND archived = 1)
BEGIN
	SELECT RAISE(ABORT, 'item is archived');
END;

CREATE TRIGGER IF NOT EXISTS events_active_item_update
BEFORE UPDATE OF item_id ON events
WHEN NEW.item_id IS NOT OLD.item_id
	AND EXISTS (SELECT 1 FROM items WHERE id = NEW.item_id AND archived = 1)
BEGIN
	SELECT RAISE(ABORT, 'item is archived');
END;
`

const relationshipSchema = `
CREATE TABLE relationships (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	source_id INTEGER NOT NULL REFERENCES items(id) ON DELETE RESTRICT,
	target_id INTEGER NOT NULL REFERENCES items(id) ON DELETE RESTRICT,
	kind TEXT NOT NULL COLLATE NOCASE,
	CHECK (source_id <> target_id),
	UNIQUE (source_id, target_id, kind)
);
CREATE INDEX relationships_target ON relationships(target_id);
`

type store struct{ *sql.DB }

type item struct {
	ID       int64
	Name     string
	Kind     string
	Notes    string
	Archived bool
	Pinned   bool
}

type relationship struct {
	ID                             int64
	SourceID, TargetID             int64
	SourceName, TargetName         string
	SourceArchived, TargetArchived bool
	Kind                           string
}

type event struct {
	ID         int64
	ItemID     sql.NullInt64
	ItemName   string
	Kind       string
	OccurredAt int64
	Title      string
	Notes      string
	Reading    string
}

type eventFilter struct {
	ItemID *int64 // nil means all items; zero means unlinked
	Kind   string
	From   *int64
	Until  *int64 // exclusive
	Page   int
	Limit  int
	Query  string
}

const pageSize = 50
const childItemKind = "Child"
const schemaVersion = 9

func connect(path, mode string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	query := url.Values{
		"mode":    {mode},
		"_pragma": {"busy_timeout(5000)", "foreign_keys(ON)"},
	}
	dsn := url.URL{Scheme: "file", Path: path, RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", dsn.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func openStore(path string) (*store, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	db, err := connect(path, "rwc")
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	return &store{db}, nil
}

func migrate(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var version int
	if err := tx.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	switch version {
	case 0:
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		fallthrough
	case 1:
		if _, err := tx.Exec(relationshipSchema); err != nil {
			return err
		}
		if _, err := tx.Exec(`PRAGMA user_version = 2`); err != nil {
			return err
		}
		fallthrough
	case 2:
		if _, err := tx.Exec(`ALTER TABLE items ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`); err != nil {
			return err
		}
		if _, err := tx.Exec(`PRAGMA user_version = 3`); err != nil {
			return err
		}
		fallthrough
	case 3:
		if _, err := tx.Exec(`
			CREATE TABLE mcp_requests (
				tool TEXT NOT NULL,
				request_id TEXT NOT NULL,
				fingerprint BLOB NOT NULL,
				record_id INTEGER NOT NULL,
				PRIMARY KEY (tool, request_id)
			);
			PRAGMA user_version = 4;`); err != nil {
			return err
		}
		fallthrough
	case 4:
		if _, err := tx.Exec(`
			CREATE TABLE maintenance_reminders (
				id INTEGER PRIMARY KEY AUTOINCREMENT,
				item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
				kind TEXT NOT NULL COLLATE NOCASE,
				period INTEGER NOT NULL CHECK (period BETWEEN 1 AND 365),
				unit TEXT NOT NULL CHECK (unit IN ('days', 'weeks', 'months')),
				UNIQUE (item_id, kind)
			);
			PRAGMA user_version = 5;`); err != nil {
			return err
		}
		fallthrough
	case 5:
		if _, err := tx.Exec(`
			CREATE TABLE care_undo (
				event_id INTEGER PRIMARY KEY REFERENCES events(id) ON DELETE CASCADE,
				token TEXT NOT NULL UNIQUE,
				expires_at INTEGER NOT NULL
			);
			CREATE TRIGGER care_undo_invalidate_on_edit
			AFTER UPDATE ON events
			BEGIN
				DELETE FROM care_undo WHERE event_id = OLD.id;
			END;
			PRAGMA user_version = 6;`); err != nil {
			return err
		}
		fallthrough
	case 6:
		if _, err := tx.Exec(`
			ALTER TABLE events ADD COLUMN care_log INTEGER NOT NULL DEFAULT 0;
			CREATE TABLE quick_buttons (
				item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
				position INTEGER NOT NULL,
				kind TEXT NOT NULL COLLATE NOCASE,
				PRIMARY KEY (item_id, position),
				UNIQUE (item_id, kind)
			);
			PRAGMA user_version = 7;`); err != nil {
			return err
		}
		fallthrough
	case 7:
		if _, err := tx.Exec(`
			ALTER TABLE quick_buttons ADD COLUMN ask_value INTEGER NOT NULL DEFAULT 0;
			PRAGMA user_version = 8;`); err != nil {
			return err
		}
		fallthrough
	case 8:
		if _, err := tx.Exec(`
			CREATE TABLE hidden_quick_buttons (
				item_id INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
				kind TEXT NOT NULL COLLATE NOCASE,
				PRIMARY KEY (item_id, kind)
			);
			PRAGMA user_version = 9;`); err != nil {
			return err
		}
	case schemaVersion:
	default:
		return fmt.Errorf("unsupported database version %d", version)
	}
	return tx.Commit()
}

func backup(source, destination string) error {
	db, err := connect(source, "ro")
	if err != nil {
		return err
	}
	defer db.Close()
	destination, err = filepath.Abs(destination)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(filepath.Dir(destination), ".hjem-backup-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	snapshot := filepath.Join(dir, "snapshot.db")
	defer os.Remove(snapshot)
	if _, err := db.Exec(`VACUUM INTO ?`, snapshot); err != nil {
		return err
	}
	if err := os.Chmod(snapshot, 0600); err != nil {
		return err
	}
	// Publish the completed snapshot atomically without overwriting an existing file.
	return os.Link(snapshot, destination)
}

func (db *store) getItem(ctx context.Context, id int64) (item, error) {
	var value item
	err := db.QueryRowContext(ctx, `SELECT id, name, kind, notes, archived, pinned FROM items WHERE id = ?`, id).
		Scan(&value.ID, &value.Name, &value.Kind, &value.Notes, &value.Archived, &value.Pinned)
	return value, err
}

func (db *store) items(ctx context.Context) ([]item, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, name, kind, notes, archived, pinned FROM items ORDER BY archived, name COLLATE NOCASE, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []item
	for rows.Next() {
		var value item
		if err := rows.Scan(&value.ID, &value.Name, &value.Kind, &value.Notes, &value.Archived, &value.Pinned); err != nil {
			return nil, err
		}
		items = append(items, value)
	}
	return items, rows.Err()
}

func (db *store) setPinned(ctx context.Context, id int64, pinned bool) error {
	return changed(db.ExecContext(ctx, `UPDATE items SET pinned = ? WHERE id = ?`, pinned, id))
}

func (db *store) saveItem(ctx context.Context, value item) (int64, error) {
	if value.ID == 0 {
		return insertItem(ctx, db, value)
	}
	return value.ID, changed(db.ExecContext(ctx, `UPDATE items SET name = ?, kind = ?, notes = ? WHERE id = ?`,
		value.Name, value.Kind, value.Notes, value.ID))
}

type sqlExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func insertItem(ctx context.Context, db sqlExecutor, value item) (int64, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO items(name, kind, notes) VALUES (?, ?, ?)`, value.Name, value.Kind, value.Notes)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func (db *store) setArchived(ctx context.Context, id int64, archived bool) error {
	return changed(db.ExecContext(ctx, `UPDATE items SET archived = ? WHERE id = ?`, archived, id))
}

func (db *store) deleteItem(ctx context.Context, id int64) error {
	return changed(db.ExecContext(ctx, `DELETE FROM items WHERE id = ?`, id))
}

func (db *store) relationships(ctx context.Context, itemID int64) ([]relationship, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT r.id, source.id, target.id, source.name, target.name, source.archived, target.archived, r.kind
		FROM relationships r
		JOIN items source ON r.source_id = source.id
		JOIN items target ON r.target_id = target.id
		WHERE r.source_id = ? OR r.target_id = ?
		ORDER BY source.name COLLATE NOCASE, r.kind, target.name COLLATE NOCASE, r.id`, itemID, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []relationship
	for rows.Next() {
		var link relationship
		if err := rows.Scan(&link.ID, &link.SourceID, &link.TargetID, &link.SourceName, &link.TargetName,
			&link.SourceArchived, &link.TargetArchived, &link.Kind); err != nil {
			return nil, err
		}
		links = append(links, link)
	}
	return links, rows.Err()
}

func (db *store) addRelationship(ctx context.Context, sourceID, targetID int64, kind string) error {
	return changed(db.ExecContext(ctx, `
		INSERT INTO relationships(source_id, target_id, kind)
		SELECT source.id, target.id, ?
		FROM items source CROSS JOIN items target
		WHERE source.id = ? AND target.id = ? AND source.archived = 0 AND target.archived = 0`, kind, sourceID, targetID))
}

func (db *store) removeRelationship(ctx context.Context, itemID, relationshipID int64) error {
	return changed(db.ExecContext(ctx, `
		DELETE FROM relationships WHERE id = ? AND (source_id = ? OR target_id = ?)`, relationshipID, itemID, itemID))
}

const selectEvent = `
SELECT e.id, e.item_id, COALESCE(i.name, ''), e.kind, e.occurred_at, e.title, e.notes, e.reading
FROM events e LEFT JOIN items i ON i.id = e.item_id`

func scanEvent(row interface{ Scan(...any) error }) (event, error) {
	var value event
	err := row.Scan(&value.ID, &value.ItemID, &value.ItemName, &value.Kind, &value.OccurredAt, &value.Title, &value.Notes, &value.Reading)
	return value, err
}

func (db *store) getEvent(ctx context.Context, id int64) (event, error) {
	return scanEvent(db.QueryRowContext(ctx, selectEvent+` WHERE e.id = ?`, id))
}

type careActivity struct {
	Kind       string
	OccurredAt int64
	Today      int
	Reading    string
}

type careSummary struct {
	Feeding, Diaper *careActivity
	Sleep           *careSleep
}

type careSleep struct {
	Since            int64
	Asleep           bool
	Elapsed          int64
	PreviousDuration sql.NullInt64
}

const previousSleepDuration = `
	CASE WHEN lower(kind) IN ('sleep started', 'woke up')
		AND lower(kind) <> LEAD(lower(kind)) OVER activity_order
		THEN occurred_at - LEAD(occurred_at) OVER activity_order
	END`

const diaperCareKinds = `'wet diaper', 'dirty diaper', 'wet + dirty diaper'`

func (db *store) careSummaries(ctx context.Context, startOfDay, now int64) (map[int64]careSummary, error) {
	rows, err := db.QueryContext(ctx, `
		WITH care_events AS (
			SELECT e.id, e.item_id, e.kind, e.occurred_at, e.reading,
				CASE
					WHEN lower(e.kind) = 'feeding' THEN 'feeding'
					WHEN lower(e.kind) IN (`+diaperCareKinds+`) THEN 'diaper'
					ELSE 'sleep'
				END AS category
			FROM events e JOIN items i ON i.id = e.item_id
			WHERE i.archived = 0 AND i.kind = ? COLLATE NOCASE AND e.occurred_at <= ?
				AND lower(e.kind) IN ('feeding', `+diaperCareKinds+`, 'sleep started', 'woke up')
		), ranked AS (
			SELECT item_id, category, kind, occurred_at, reading,
				SUM(occurred_at >= ?) OVER (PARTITION BY item_id, category) AS today,
				ROW_NUMBER() OVER activity_order AS position,
				`+previousSleepDuration+` AS previous_duration
			FROM care_events
			WINDOW activity_order AS (PARTITION BY item_id, category ORDER BY occurred_at DESC, id DESC)
		)
		SELECT item_id, category, kind, occurred_at, today, reading, previous_duration
		FROM ranked WHERE position = 1`, childItemKind, now, startOfDay)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	summaries := make(map[int64]careSummary)
	for rows.Next() {
		var itemID int64
		var category string
		var activity careActivity
		var previousDuration sql.NullInt64
		if err := rows.Scan(&itemID, &category, &activity.Kind, &activity.OccurredAt, &activity.Today, &activity.Reading, &previousDuration); err != nil {
			return nil, err
		}
		summary := summaries[itemID]
		switch category {
		case "feeding":
			summary.Feeding = &activity
		case "diaper":
			summary.Diaper = &activity
		case "sleep":
			summary.Sleep = &careSleep{
				Since: activity.OccurredAt, Asleep: strings.EqualFold(activity.Kind, "Sleep started"),
				Elapsed: now - activity.OccurredAt, PreviousDuration: previousDuration,
			}
		}
		summaries[itemID] = summary
	}
	return summaries, rows.Err()
}

func (db *store) careEventsForDay(ctx context.Context, from, until int64) (map[int64][]event, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT e.id, e.item_id, i.name, e.kind, e.occurred_at, e.title, e.notes, e.reading
		FROM events e JOIN items i ON i.id = e.item_id
		WHERE i.archived = 0 AND i.kind = ? COLLATE NOCASE
			AND e.occurred_at >= ? AND e.occurred_at < ?
			AND (e.care_log = 1 OR lower(e.kind) IN ('feeding', `+diaperCareKinds+`, 'sleep started', 'woke up', 'bath', `+growthCareKinds+`))
		ORDER BY e.occurred_at DESC, e.id DESC`, childItemKind, from, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	history := make(map[int64][]event)
	for rows.Next() {
		value, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		id := value.ItemID.Int64
		history[id] = append(history[id], value)
	}
	return history, rows.Err()
}

type careStretch struct {
	Start, End, Seconds  int64
	Asleep, Ongoing      bool
	StartedEarlier       bool
	ContinuesIntoNextDay bool
}

func (db *store) careStretchesForDay(ctx context.Context, from, until, now int64) (map[int64][]careStretch, error) {
	rows, err := db.QueryContext(ctx, `
		WITH ranked AS (
			SELECT e.id, item_id, lower(e.kind) AS state, occurred_at,
				`+previousSleepDuration+` AS duration,
				ROW_NUMBER() OVER activity_order AS position
			FROM events e
			JOIN (SELECT id FROM items WHERE archived = 0 AND kind = ? COLLATE NOCASE) i ON i.id = e.item_id
			WHERE occurred_at <= ? AND lower(e.kind) IN ('sleep started', 'woke up')
			WINDOW activity_order AS (PARTITION BY item_id ORDER BY occurred_at DESC, e.id DESC)
		), stretches AS (
			SELECT id, item_id, occurred_at - duration AS started_at, occurred_at AS ended_at,
				state = 'woke up' AS asleep, 0 AS ongoing
			FROM ranked WHERE duration > 0
			UNION ALL
			SELECT id, item_id, occurred_at, ?, state = 'sleep started', 1
			FROM ranked WHERE position = 1 AND occurred_at < ?
		)
		SELECT item_id, started_at, ended_at, asleep, ongoing FROM stretches
		WHERE ended_at > ? AND started_at < ?
		ORDER BY started_at DESC, id DESC`, childItemKind, now, now, now, from, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	days := make(map[int64][]careStretch)
	for rows.Next() {
		var itemID, startedAt, endedAt int64
		var stretch careStretch
		if err := rows.Scan(&itemID, &startedAt, &endedAt, &stretch.Asleep, &stretch.Ongoing); err != nil {
			return nil, err
		}
		stretch.Start, stretch.End = max(startedAt, from), min(endedAt, until)
		stretch.Seconds = stretch.End - stretch.Start
		stretch.StartedEarlier = startedAt < from
		stretch.ContinuesIntoNextDay = endedAt > until
		days[itemID] = append(days[itemID], stretch)
	}
	return days, rows.Err()
}

func (db *store) events(ctx context.Context, filter eventFilter) ([]event, bool, error) {
	var clauses []string
	var args []any
	if filter.ItemID != nil {
		if *filter.ItemID == 0 {
			clauses = append(clauses, "e.item_id IS NULL")
		} else {
			clauses = append(clauses, "e.item_id = ?")
			args = append(args, *filter.ItemID)
		}
	}
	if filter.Kind != "" {
		clauses = append(clauses, "e.kind = ? COLLATE NOCASE")
		args = append(args, filter.Kind)
	}
	if filter.Query != "" {
		clauses = append(clauses, `(
			instr(lower(COALESCE(i.name, '')), lower(?)) > 0 OR
			instr(lower(e.kind), lower(?)) > 0 OR
			instr(lower(e.title), lower(?)) > 0 OR
			instr(lower(e.notes), lower(?)) > 0 OR
			instr(lower(e.reading), lower(?)) > 0
		)`)
		args = append(args, filter.Query, filter.Query, filter.Query, filter.Query, filter.Query)
	}
	if filter.From != nil {
		clauses = append(clauses, "e.occurred_at >= ?")
		args = append(args, *filter.From)
	}
	if filter.Until != nil {
		clauses = append(clauses, "e.occurred_at < ?")
		args = append(args, *filter.Until)
	}
	query := selectEvent
	if len(clauses) > 0 {
		query += ` WHERE ` + strings.Join(clauses, ` AND `)
	}
	query += ` ORDER BY e.occurred_at DESC, e.id DESC LIMIT ? OFFSET ?`
	limit := filter.Limit
	if limit == 0 {
		limit = pageSize
	}
	args = append(args, limit+1, (filter.Page-1)*limit)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()

	var events []event
	for rows.Next() {
		value, err := scanEvent(rows)
		if err != nil {
			return nil, false, err
		}
		events = append(events, value)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if len(events) > limit {
		return events[:limit], true, nil
	}
	return events, false, nil
}

func (db *store) eventKinds(ctx context.Context, itemID *int64) ([]string, error) {
	query := `SELECT kind FROM events GROUP BY kind COLLATE NOCASE ORDER BY kind COLLATE NOCASE`
	var args []any
	if itemID != nil {
		query = `SELECT kind FROM events e WHERE item_id = ?
			AND NOT EXISTS (SELECT 1 FROM hidden_quick_buttons h WHERE h.item_id = e.item_id AND h.kind = e.kind)
			GROUP BY kind COLLATE NOCASE
			ORDER BY MAX(occurred_at) DESC, MAX(id) DESC LIMIT 4`
		args = append(args, *itemID)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var kinds []string
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			return nil, err
		}
		kinds = append(kinds, kind)
	}
	return kinds, rows.Err()
}

func (db *store) maintenanceReminders(ctx context.Context, now int64) ([]maintenanceReminder, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT r.id, r.item_id, i.name, r.kind, r.period, r.unit, latest.occurred_at
		FROM maintenance_reminders r JOIN items i ON i.id = r.item_id
		LEFT JOIN events latest ON latest.id = (
			SELECT e.id FROM events e
			WHERE e.item_id = r.item_id AND e.kind = r.kind COLLATE NOCASE AND e.occurred_at <= ?
			ORDER BY e.occurred_at DESC, e.id DESC LIMIT 1
		)
		WHERE i.archived = 0
		ORDER BY i.name COLLATE NOCASE, r.kind, r.id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var reminders []maintenanceReminder
	for rows.Next() {
		var r maintenanceReminder
		if err := rows.Scan(&r.ID, &r.ItemID, &r.ItemName, &r.Kind, &r.Period, &r.Unit, &r.LastAt); err != nil {
			return nil, err
		}
		reminders = append(reminders, r)
	}
	return reminders, rows.Err()
}

func (db *store) getMaintenanceReminder(ctx context.Context, id int64) (maintenanceReminder, error) {
	var r maintenanceReminder
	err := db.QueryRowContext(ctx, `
		SELECT r.id, r.item_id, i.name, r.kind, r.period, r.unit
		FROM maintenance_reminders r JOIN items i ON i.id = r.item_id
		WHERE r.id = ? AND i.archived = 0`, id).
		Scan(&r.ID, &r.ItemID, &r.ItemName, &r.Kind, &r.Period, &r.Unit)
	return r, err
}

func (db *store) saveMaintenanceReminder(ctx context.Context, r maintenanceReminder) error {
	if r.ID == 0 {
		return changed(db.ExecContext(ctx, `
			INSERT INTO maintenance_reminders (item_id, kind, period, unit)
			SELECT id, ?, ?, ? FROM items WHERE id = ? AND archived = 0`,
			r.Kind, r.Period, r.Unit, r.ItemID))
	}
	return changed(db.ExecContext(ctx, `
		UPDATE maintenance_reminders SET item_id = ?, kind = ?, period = ?, unit = ?
		WHERE id = ?
			AND EXISTS (SELECT 1 FROM items WHERE id = maintenance_reminders.item_id AND archived = 0)
			AND EXISTS (SELECT 1 FROM items WHERE id = ? AND archived = 0)`,
		r.ItemID, r.Kind, r.Period, r.Unit, r.ID, r.ItemID))
}

func (db *store) deleteMaintenanceReminder(ctx context.Context, id int64) error {
	return changed(db.ExecContext(ctx, `DELETE FROM maintenance_reminders WHERE id = ?`, id))
}

func (db *store) saveEvent(ctx context.Context, value event, childOnly bool) (int64, error) {
	if value.ID == 0 {
		return insertEvent(ctx, db, value, childOnly)
	}
	return value.ID, changed(db.ExecContext(ctx, `UPDATE events SET item_id = ?, kind = ?, occurred_at = ?, title = ?, notes = ?, reading = ? WHERE id = ?`,
		value.ItemID, value.Kind, value.OccurredAt, value.Title, value.Notes, value.Reading, value.ID))
}

func insertEvent(ctx context.Context, db sqlExecutor, value event, childOnly bool) (int64, error) {
	result, err := db.ExecContext(ctx, `INSERT INTO events(item_id, kind, occurred_at, title, notes, reading, care_log)
		SELECT ?, ?, ?, ?, ?, ?, ? OR EXISTS (
			SELECT 1 FROM quick_buttons b JOIN items i ON i.id = b.item_id
			WHERE b.item_id = ? AND b.kind = ? AND i.kind = 'Child' COLLATE NOCASE
		)
		WHERE NOT ? OR EXISTS (
			SELECT 1 FROM items WHERE id = ? AND archived = 0 AND kind = ? COLLATE NOCASE
		)`, value.ItemID, value.Kind, value.OccurredAt, value.Title, value.Notes, value.Reading,
		childOnly, value.ItemID, value.Kind, childOnly, value.ItemID, childItemKind)
	if err := changed(result, err); err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func (db *store) deleteEvent(ctx context.Context, id int64) error {
	return changed(db.ExecContext(ctx, `DELETE FROM events WHERE id = ?`, id))
}

func (db *store) saveCareEvent(ctx context.Context, value event, previousToken, token string, now, expiresAt, confirmedID int64) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	id, err := insertEvent(ctx, tx, value, true)
	if err != nil {
		return 0, err
	}
	// Check after acquiring the write lock so simultaneous submissions cannot
	// both pass the check. A warning rolls the tentative insert back.
	var duplicate int64
	err = tx.QueryRowContext(ctx, `SELECT id FROM events WHERE item_id = ? AND id <> ?
		AND kind = ? COLLATE NOCASE AND reading = ? AND title = ? AND notes = ?
		AND occurred_at BETWEEN ? AND ? ORDER BY id DESC LIMIT 1`,
		value.ItemID, id, value.Kind, value.Reading, value.Title, value.Notes,
		value.OccurredAt-60, value.OccurredAt+60).Scan(&duplicate)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	if duplicate != 0 && duplicate != confirmedID {
		return duplicate, errDuplicateCare
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM care_undo WHERE expires_at <= ? OR token = ?`, now, previousToken); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO care_undo (event_id, token, expires_at) VALUES (?, ?, ?)`, id, token, expiresAt); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

func (db *store) canUndoCare(ctx context.Context, id int64, token string, now int64) (bool, error) {
	var allowed bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM care_undo WHERE event_id = ? AND token = ? AND expires_at > ?
	)`, id, token, now).Scan(&allowed)
	return allowed, err
}

func (db *store) undoCareEvent(ctx context.Context, id int64, token string, now int64) error {
	return changed(db.ExecContext(ctx, `DELETE FROM events WHERE id = ? AND id IN (
		SELECT event_id FROM care_undo WHERE token = ? AND expires_at > ?
	)`, id, token, now))
}

func changed(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return sql.ErrNoRows
	}
	return err
}

func isConstraint(err error) bool {
	var sqliteErr interface{ Code() int }
	return errors.As(err, &sqliteErr) && sqliteErr.Code()&0xff == 19 // SQLITE_CONSTRAINT
}
