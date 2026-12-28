package sqldb

import (
	"context"
	"database/sql"
	"errors"

	"github.com/bilaldmr/colony/internal/kernel/errs"
	"github.com/bilaldmr/colony/internal/site"
)

func (s *Store) AddSite(ctx context.Context, st site.Site) error {
	if err := checkName(st.Name); err != nil {
		return err
	}
	_, err := s.exec(ctx, "INSERT INTO sites(name,codebase,status) VALUES (?,?,?)", st.Name, st.Codebase, st.Status)
	if s.d.isDup(err) {
		return errs.ErrExists
	}
	return err
}

func (s *Store) GetSite(ctx context.Context, name string) (site.Site, error) {
	var st site.Site
	err := s.row(ctx, "SELECT name,codebase,status,created_at FROM sites WHERE name=?", name).
		Scan(&st.Name, &st.Codebase, &st.Status, &st.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return st, errs.ErrNotFound
	}
	return st, err
}

func (s *Store) ListSites(ctx context.Context, cb string) ([]site.Site, error) {
	q, args := "SELECT name,codebase,status,created_at FROM sites", []any{}
	if cb != "" {
		q += " WHERE codebase=?"
		args = append(args, cb)
	}
	rows, err := s.query(ctx, q+" ORDER BY name", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []site.Site
	for rows.Next() {
		var st site.Site
		if err := rows.Scan(&st.Name, &st.Codebase, &st.Status, &st.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

func (s *Store) SetSiteStatus(ctx context.Context, name, status string) error {
	res, err := s.exec(ctx, "UPDATE sites SET status=? WHERE name=?", status, name)
	if err != nil {
		return err
	}
	// MariaDB reports 0 affected rows when the status is unchanged; confirm existence.
	if n, _ := res.RowsAffected(); n == 0 {
		_, err := s.GetSite(ctx, name)
		return err
	}
	return nil
}

func (s *Store) DeleteSite(ctx context.Context, name string) error {
	res, err := s.exec(ctx, "DELETE FROM sites WHERE name=?", name)
	if err != nil {
		return err
	}
	return notFoundIfNone(res)
}
