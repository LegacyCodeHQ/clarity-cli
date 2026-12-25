package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// CommitEvidence identifies the checkout and exact changes sampled around a graph build.
type CommitEvidence struct {
	Ref         string
	BaseCommit  string
	Fingerprint string
}

// AppendSnapshot writes one snapshot into sessionID's snapshot stream,
// called as each snapshot is produced (not batched) so a crash or kill
// loses at most the single write in flight, never the whole session.
func AppendSnapshot(db *sql.DB, sessionID int64, position int, source, format, kind string, createdAt time.Time) error {
	return AppendSnapshotWithEvidence(db, sessionID, position, source, format, kind, createdAt, CommitEvidence{})
}

func AppendSnapshotWithEvidence(db *sql.DB, sessionID int64, position int, source, format, kind string, createdAt time.Time, evidence CommitEvidence) error {
	var encoded any
	if evidence != (CommitEvidence{}) {
		data, err := json.Marshal(evidence)
		if err != nil {
			return err
		}
		encoded = string(data)
	}
	insertSQL := `INSERT INTO snapshots (session_id, position, source, format, kind, created_at, commit_evidence)
		VALUES (?, ?, ?, ?, ?, ?, ?)`
	_, err := db.Exec(insertSQL, sessionID, position, source, format, kind, createdAt, encoded)
	if err != nil {
		return fmt.Errorf("append snapshot for session %d: %w", sessionID, err)
	}
	return nil
}

// PreviousOpenSessionEvidence reads only the latest snapshot of the most recent
// open session from an earlier run. Legacy snapshots return empty evidence.
func PreviousOpenSessionEvidence(db *sql.DB, worktreeID string, runID int64) (int64, CommitEvidence, error) {
	query := `SELECT s.id, (SELECT commit_evidence FROM snapshots WHERE session_id = s.id ORDER BY position DESC LIMIT 1)
		FROM sessions s WHERE s.worktree_id = ? AND s.closed_at IS NULL AND s.run_id < ?
		ORDER BY s.number DESC LIMIT 1`
	var sessionID int64
	var encoded sql.NullString
	var evidence CommitEvidence
	err := db.QueryRow(query, worktreeID, runID).Scan(&sessionID, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, evidence, nil
	}
	if err != nil {
		return 0, evidence, fmt.Errorf("read commit evidence for worktree %s: %w", worktreeID, err)
	}
	if encoded.Valid {
		if err := json.Unmarshal([]byte(encoded.String), &evidence); err != nil {
			return 0, CommitEvidence{}, fmt.Errorf("decode commit evidence for session %d: %w", sessionID, err)
		}
	}
	return sessionID, evidence, nil
}
