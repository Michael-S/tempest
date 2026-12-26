package database

import (
	"database/sql"
	"errors"

	"capnproto.org/go/capnp/v3/exc"
	"zenhack.net/go/tempest/internal/common/types"
)

// GrainStandbyOverride is the per-grain standby configuration (M17-10).
// Nil fields mean "use the server-wide setting" (GRAIN_STANDBY_TIMEOUT /
// GRAIN_STANDBY_ENABLED). TimeoutSeconds, when set, must be within the bounds
// from settings.ParseStandbyTimeout.
type GrainStandbyOverride struct {
	TimeoutSeconds *int64
	Disabled       *bool
}

// GrainStandby returns the grain's standby overrides. A grain without
// overrides has both fields nil. ErrNoSuchGrain is returned when the grain
// does not exist.
func (tx Tx) GrainStandby(grainID types.GrainID) (GrainStandbyOverride, error) {
	var (
		timeout  sql.NullInt64
		disabled sql.NullInt64
	)
	err := tx.sqlTx.QueryRow(
		`SELECT standbyTimeout, standbyDisabled FROM grains WHERE id = ?`,
		grainID,
	).Scan(&timeout, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return GrainStandbyOverride{}, ErrNoSuchGrain
	}
	if err != nil {
		return GrainStandbyOverride{}, exc.WrapError("GrainStandby", err)
	}
	return grainStandbyFromColumns(timeout, disabled), nil
}

// AllGrainStandby returns every grain's standby overrides, keyed by grain id.
// Grains without overrides are omitted. The standby sweep reads this once per
// pass instead of querying per grain.
func (tx Tx) AllGrainStandby() (map[types.GrainID]GrainStandbyOverride, error) {
	rows, err := tx.sqlTx.Query(
		`SELECT id, standbyTimeout, standbyDisabled FROM grains
		 WHERE standbyTimeout IS NOT NULL OR standbyDisabled IS NOT NULL`)
	if err != nil {
		return nil, exc.WrapError("AllGrainStandby", err)
	}
	defer rows.Close()
	ret := make(map[types.GrainID]GrainStandbyOverride)
	for rows.Next() {
		var (
			id       types.GrainID
			timeout  sql.NullInt64
			disabled sql.NullInt64
		)
		if err := rows.Scan(&id, &timeout, &disabled); err != nil {
			return nil, exc.WrapError("AllGrainStandby", err)
		}
		ret[id] = grainStandbyFromColumns(timeout, disabled)
	}
	if err := rows.Err(); err != nil {
		return nil, exc.WrapError("AllGrainStandby", err)
	}
	return ret, nil
}

// SetGrainStandby stores the grain's standby overrides. A nil field writes
// NULL (clears that override and reverts to the server-wide setting). Returns
// ErrNoSuchGrain when the grain does not exist.
func (tx Tx) SetGrainStandby(grainID types.GrainID, o GrainStandbyOverride) error {
	var timeout, disabled any
	if o.TimeoutSeconds != nil {
		timeout = *o.TimeoutSeconds
	}
	if o.Disabled != nil {
		if *o.Disabled {
			disabled = 1
		} else {
			disabled = 0
		}
	}
	res, err := tx.sqlTx.Exec(
		`UPDATE grains SET standbyTimeout = ?, standbyDisabled = ? WHERE id = ?`,
		timeout, disabled, grainID,
	)
	if err != nil {
		return exc.WrapError("SetGrainStandby", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return exc.WrapError("SetGrainStandby", err)
	}
	if n == 0 {
		return ErrNoSuchGrain
	}
	return nil
}

func grainStandbyFromColumns(timeout, disabled sql.NullInt64) GrainStandbyOverride {
	var o GrainStandbyOverride
	if timeout.Valid {
		v := timeout.Int64
		o.TimeoutSeconds = &v
	}
	if disabled.Valid {
		v := disabled.Int64 != 0
		o.Disabled = &v
	}
	return o
}
