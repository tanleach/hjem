package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
)

func (db *store) searchItems(ctx context.Context, query, kind string, includeArchived bool, limit, offset int) ([]item, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, name, kind, archived FROM items
		WHERE (? OR archived = 0) AND (? = '' OR kind = ? COLLATE NOCASE)
			AND instr(lower(name), lower(?)) > 0
		ORDER BY archived, name COLLATE NOCASE, id LIMIT ? OFFSET ?`,
		includeArchived, kind, kind, query, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	items := make([]item, 0)
	for rows.Next() {
		var value item
		if err := rows.Scan(&value.ID, &value.Name, &value.Kind, &value.Archived); err != nil {
			return nil, err
		}
		items = append(items, value)
	}
	return items, rows.Err()
}

type sleepStretch struct {
	EndedAt int64
	Seconds int64
	Asleep  bool
}

// A stretch is returned in the window in which it ended, even if it began earlier.
func (db *store) sleepStretches(ctx context.Context, childID, from, until int64, limit int) ([]sleepStretch, error) {
	rows, err := db.QueryContext(ctx, `
		WITH stretches AS (
			SELECT id, kind, occurred_at, `+previousSleepDuration+` AS duration
			FROM events
			WHERE item_id = ? AND occurred_at < ? AND lower(kind) IN ('sleep started', 'woke up')
			WINDOW activity_order AS (ORDER BY occurred_at DESC, id DESC)
		)
		SELECT occurred_at, duration, lower(kind) = 'woke up'
		FROM stretches WHERE occurred_at >= ? AND duration IS NOT NULL
		ORDER BY occurred_at DESC, id DESC LIMIT ?`, childID, until, from, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var stretches []sleepStretch
	for rows.Next() {
		var value sleepStretch
		if err := rows.Scan(&value.EndedAt, &value.Seconds, &value.Asleep); err != nil {
			return nil, err
		}
		stretches = append(stretches, value)
	}
	return stretches, rows.Err()
}

// Reserve the request ID before reading or inserting records, so concurrent
// retries serialize. The reservation and creation commit together.
func (db *store) mcpCreateOnce(ctx context.Context, tool, requestID string, input any, create func(*sql.Tx) (int64, error)) (int64, error) {
	payload, err := json.Marshal(input)
	if err != nil {
		return 0, err
	}
	fingerprint := sha256.Sum256(payload)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	result, err := tx.ExecContext(ctx, `INSERT INTO mcp_requests (tool, request_id, fingerprint, record_id)
		VALUES (?, ?, ?, 0) ON CONFLICT (tool, request_id) DO NOTHING`, tool, requestID, fingerprint[:])
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if count == 0 {
		var previous []byte
		var recordID int64
		err := tx.QueryRowContext(ctx, `SELECT fingerprint, record_id FROM mcp_requests WHERE tool = ? AND request_id = ?`,
			tool, requestID).Scan(&previous, &recordID)
		if err != nil {
			return 0, err
		}
		if !bytes.Equal(previous, fingerprint[:]) {
			return 0, validationError("This request ID was already used with different arguments.")
		}
		return recordID, nil
	}

	recordID, err := create(tx)
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE mcp_requests SET record_id = ? WHERE tool = ? AND request_id = ?`, recordID, tool, requestID); err != nil {
		return 0, err
	}
	return recordID, tx.Commit()
}

func mcpEventByID(ctx context.Context, tx *sql.Tx, id int64) (event, error) {
	return scanEvent(tx.QueryRowContext(ctx, selectEvent+` WHERE e.id = ?`, id))
}

func mcpItemByID(ctx context.Context, tx *sql.Tx, id int64) (item, error) {
	var value item
	err := tx.QueryRowContext(ctx, `SELECT id, name, kind, notes, archived, pinned FROM items WHERE id = ?`, id).
		Scan(&value.ID, &value.Name, &value.Kind, &value.Notes, &value.Archived, &value.Pinned)
	return value, err
}

func mcpUpdateEvent(ctx context.Context, tx *sql.Tx, value event) error {
	return changed(tx.ExecContext(ctx, `UPDATE events SET item_id = ?, kind = ?, occurred_at = ?, title = ?, notes = ?, reading = ? WHERE id = ?`,
		value.ItemID, value.Kind, value.OccurredAt, value.Title, value.Notes, value.Reading, value.ID))
}

func mcpUpdateItem(ctx context.Context, tx *sql.Tx, value item) error {
	return changed(tx.ExecContext(ctx, `UPDATE items SET name = ?, kind = ?, notes = ? WHERE id = ?`,
		value.Name, value.Kind, value.Notes, value.ID))
}

func mcpDeleteEvent(ctx context.Context, tx *sql.Tx, id int64) error {
	return changed(tx.ExecContext(ctx, `DELETE FROM events WHERE id = ?`, id))
}

func mcpDeleteItem(ctx context.Context, tx *sql.Tx, id int64) error {
	return changed(tx.ExecContext(ctx, `DELETE FROM items WHERE id = ?`, id))
}
