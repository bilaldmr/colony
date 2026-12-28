package sqldb

import (
	"context"
	"database/sql"
	"errors"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel/errs"
)

func (s *Store) AddCodebase(ctx context.Context, c codebase.Codebase) error {
	if err := checkName(c.Name); err != nil {
		return err
	}
	_, err := s.exec(ctx, "INSERT INTO codebases(name,image,port,docroot,runtime) VALUES (?,?,?,?,?)", c.Name, c.Image, c.Port, c.Docroot, c.Runtime)
	if s.d.isDup(err) {
		return errs.ErrExists
	}
	return err
}

// UpdateCodebase sets the image, port and docroot of an existing codebase;
// its runtime is fixed.
func (s *Store) UpdateCodebase(ctx context.Context, c codebase.Codebase) error {
	res, err := s.exec(ctx, "UPDATE codebases SET image=?, port=?, docroot=? WHERE name=?", c.Image, c.Port, c.Docroot, c.Name)
	if err != nil {
		return err
	}
	// MariaDB reports 0 affected rows when nothing changed; confirm existence.
	if n, _ := res.RowsAffected(); n == 0 {
		_, err = s.GetCodebase(ctx, c.Name)
	}
	return err
}

func (s *Store) GetCodebase(ctx context.Context, name string) (codebase.Codebase, error) {
	var c codebase.Codebase
	err := s.row(ctx, "SELECT name,image,port,docroot,runtime,created_at FROM codebases WHERE name=?", name).
		Scan(&c.Name, &c.Image, &c.Port, &c.Docroot, &c.Runtime, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, errs.ErrNotFound
	}
	return c, err
}

func (s *Store) ListCodebases(ctx context.Context) ([]codebase.Codebase, error) {
	rows, err := s.query(ctx, "SELECT name,image,port,docroot,runtime,created_at FROM codebases ORDER BY name")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []codebase.Codebase
	for rows.Next() {
		var c codebase.Codebase
		if err := rows.Scan(&c.Name, &c.Image, &c.Port, &c.Docroot, &c.Runtime, &c.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// DeleteCodebase fails while sites still reference it (FK RESTRICT).
func (s *Store) DeleteCodebase(ctx context.Context, name string) error {
	res, err := s.exec(ctx, "DELETE FROM codebases WHERE name=?", name)
	if err != nil {
		return err
	}
	return notFoundIfNone(res)
}
