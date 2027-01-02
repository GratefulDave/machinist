package tickets

import (
	"context"
	"time"
)

// AutoStageOverride stores an admin-configured runtime override for one stage
// in an Auto classifier mode (triage or one of its route_targets pipelines).
type AutoStageOverride struct {
	Mode      string    `json:"mode"`
	Stage     string    `json:"stage"`
	Harness   string    `json:"harness,omitempty"`
	Transport string    `json:"transport,omitempty"`
	Model     string    `json:"model,omitempty"`
	Effort    string    `json:"effort,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
}

func scanAutoStageOverrides(rows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
	Close() error
}) ([]AutoStageOverride, error) {
	defer rows.Close()
	overrides := []AutoStageOverride{}
	for rows.Next() {
		var o AutoStageOverride
		var updated string
		if err := rows.Scan(&o.Mode, &o.Stage, &o.Harness, &o.Transport, &o.Model, &o.Effort, &o.UpdatedBy, &updated); err != nil {
			return nil, err
		}
		if at, err := time.Parse(time.RFC3339Nano, updated); err == nil {
			o.UpdatedAt = at
		}
		overrides = append(overrides, o)
	}
	return overrides, rows.Err()
}

// AutoStageOverrides returns all saved Auto mode stage overrides ordered by mode and stage.
func (s *Store) AutoStageOverrides(ctx context.Context) ([]AutoStageOverride, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT mode, stage, harness, transport, model, effort, updated_by, updated_at FROM auto_mode_overrides ORDER BY mode, stage`)
	if err != nil {
		return nil, err
	}
	return scanAutoStageOverrides(rows)
}

// AutoModeOverrides returns saved overrides for a single Auto mode ordered by stage.
func (s *Store) AutoModeOverrides(ctx context.Context, mode string) ([]AutoStageOverride, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT mode, stage, harness, transport, model, effort, updated_by, updated_at FROM auto_mode_overrides WHERE mode = ? ORDER BY stage`, mode)
	if err != nil {
		return nil, err
	}
	return scanAutoStageOverrides(rows)
}

// ReplaceAutoStageOverrides replaces all saved Auto mode overrides atomically.
func (s *Store) ReplaceAutoStageOverrides(ctx context.Context, overrides []AutoStageOverride, updatedBy string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := txQuerier{tx: tx, dialect: s.dialect}
	if _, err := q.ExecContext(ctx, `DELETE FROM auto_mode_overrides`); err != nil {
		return err
	}
	now := stamp(s.now().UTC())
	for _, o := range overrides {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO auto_mode_overrides(mode, stage, harness, transport, model, effort, updated_by, updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			o.Mode, o.Stage, o.Harness, o.Transport, o.Model, o.Effort, updatedBy, now,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplaceAutoModeOverrides replaces all saved overrides for one Auto mode atomically.
func (s *Store) ReplaceAutoModeOverrides(ctx context.Context, mode string, overrides []AutoStageOverride, updatedBy string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := txQuerier{tx: tx, dialect: s.dialect}
	if _, err := q.ExecContext(ctx, `DELETE FROM auto_mode_overrides WHERE mode = ?`, mode); err != nil {
		return err
	}
	now := stamp(s.now().UTC())
	for _, o := range overrides {
		if _, err := q.ExecContext(ctx,
			`INSERT INTO auto_mode_overrides(mode, stage, harness, transport, model, effort, updated_by, updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			mode, o.Stage, o.Harness, o.Transport, o.Model, o.Effort, updatedBy, now,
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ResetAutoStageOverrides deletes saved overrides for mode, or all modes when mode is empty.
func (s *Store) ResetAutoStageOverrides(ctx context.Context, mode string) error {
	if mode == "" {
		_, err := s.q().ExecContext(ctx, `DELETE FROM auto_mode_overrides`)
		return err
	}
	_, err := s.q().ExecContext(ctx, `DELETE FROM auto_mode_overrides WHERE mode = ?`, mode)
	return err
}
