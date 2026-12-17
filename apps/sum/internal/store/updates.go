package store

import (
	"context"
	"errors"
)

type Update struct {
	Sequence int64  `json:"sequence"`
	Kind     string `json:"kind"`
}
type Updates struct {
	Items      []Update `json:"items"`
	Resnapshot bool     `json:"resnapshot"`
}

func (s *Store) Updates(ctx context.Context, space string, after int64) (Updates, error) {
	result := Updates{Items: []Update{}}
	if !validSpace(space) || after < 0 {
		return result, errors.New("invalid update cursor")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	var latest int64
	if err = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(updates.sequence),0) FROM updates JOIN spaces ON spaces.id=updates.space_id WHERE spaces.name=?`, space).Scan(&latest); err != nil {
		return result, err
	}
	if after > latest {
		result.Resnapshot = true
		return result, tx.Commit()
	}
	rows, err := tx.QueryContext(ctx, `SELECT updates.sequence,updates.kind FROM updates JOIN spaces ON spaces.id=updates.space_id WHERE spaces.name=? AND updates.sequence>? ORDER BY updates.sequence LIMIT 128`, space, after)
	if err != nil {
		return result, err
	}
	next := after + 1
	for rows.Next() {
		var u Update
		if err = rows.Scan(&u.Sequence, &u.Kind); err != nil {
			rows.Close()
			return result, err
		}
		if u.Sequence != next {
			result.Resnapshot = true
			result.Items = []Update{}
			break
		}
		result.Items = append(result.Items, u)
		next++
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return result, err
	}
	if err = rows.Close(); err != nil {
		return result, err
	}
	if len(result.Items) == 0 && after < latest {
		result.Resnapshot = true
	}
	return result, tx.Commit()
}
