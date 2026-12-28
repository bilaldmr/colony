package sqldb

import (
	"context"

	"github.com/bilaldmr/colony/internal/site"
)

func (s *Store) AddDomain(ctx context.Context, d site.Domain) error {
	primary := 0 // is_primary is 0/1 on both engines
	if d.Primary {
		primary = 1
	}
	_, err := s.exec(ctx, "INSERT INTO domains(host,site,is_primary) VALUES (?,?,?)", d.Host, d.Site, primary)
	if s.d.isDup(err) {
		var owner string
		if qerr := s.row(ctx, "SELECT site FROM domains WHERE host=?", d.Host).Scan(&owner); qerr != nil {
			return qerr
		}
		return site.ErrDomainTaken{Host: d.Host, Site: owner}
	}
	return err
}

func (s *Store) RemoveDomain(ctx context.Context, host string) error {
	res, err := s.exec(ctx, "DELETE FROM domains WHERE host=?", host)
	if err != nil {
		return err
	}
	return notFoundIfNone(res)
}

func (s *Store) MoveDomain(ctx context.Context, host, siteName string) error {
	res, err := s.exec(ctx, "UPDATE domains SET site=? WHERE host=?", siteName, host)
	if err != nil {
		return err
	}
	return notFoundIfNone(res)
}

func (s *Store) ListDomains(ctx context.Context, siteName string) ([]site.Domain, error) {
	q, args := "SELECT host,site,is_primary FROM domains", []any{}
	if siteName != "" {
		q += " WHERE site=?"
		args = append(args, siteName)
	}
	rows, err := s.query(ctx, q+" ORDER BY host", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []site.Domain
	for rows.Next() {
		var d site.Domain
		if err := rows.Scan(&d.Host, &d.Site, &d.Primary); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}
