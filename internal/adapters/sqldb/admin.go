package sqldb

import (
	"context"
)

func (s *Store) EnsureUser(ctx context.Context, user, password string) error {
	if err := checkIdent(user); err != nil {
		return err
	}
	return s.d.ensureUser(ctx, s.db, user, password)
}

func (s *Store) CreateSiteDatabase(ctx context.Context, db, user string) error {
	if err := checkIdent(db, user); err != nil {
		return err
	}
	return s.d.createSiteDB(ctx, s.db, db, user)
}

// DropSiteDatabase revokes user's rights on db, then drops db.
func (s *Store) DropSiteDatabase(ctx context.Context, db, user string) error {
	if err := checkIdent(db, user); err != nil {
		return err
	}
	return s.d.dropSiteDB(ctx, s.db, db, user)
}

func (s *Store) GrantRegistryRead(ctx context.Context, user string) error {
	if err := checkIdent(user); err != nil {
		return err
	}
	return s.d.grantRegistryRead(ctx, s.db, user)
}
