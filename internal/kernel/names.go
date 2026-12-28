// Package kernel is the shared kernel: naming rules, configuration and the lock port.
package kernel

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
)

var (
	nameRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{1,30}$`)
	labelRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// Locker takes the global colony lock. Mutating commands hold it for their whole run.
type Locker interface {
	Lock(ctx context.Context) (unlock func(), err error)
}

// ValidateName checks a site or codebase name.
func ValidateName(name string) error {
	if !nameRE.MatchString(name) {
		return errors.New("invalid name " + strconv.Quote(name) + ": must match " + nameRE.String())
	}
	return nil
}

// SiteDB returns the database name for a site.
func SiteDB(site string) string {
	return "site_" + strings.ReplaceAll(site, "-", "_")
}

// CodebaseUser is the database user (PostgreSQL: role) of a codebase.
func CodebaseUser(name string) string { return "cb_" + strings.ReplaceAll(name, "-", "_") }

// Names shared with runtimes/drupal/colony.settings.php and stack/stack.yml.tmpl,
// which spell them out: keep them in sync.
const (
	DBRootSecret     = "colony_db_root"     // database root (postgres) password
	RegistryROSecret = "colony_registry_ro" // password of RegistryUser
	RegistryUser     = "colony_ro"          // read-only registry user
)

// CodebaseDBSecret holds the password of CodebaseUser(name).
func CodebaseDBSecret(name string) string { return "colony_cb_" + name + "_db" }

// CodebaseSaltSecret holds the hash salt of a codebase.
func CodebaseSaltSecret(name string) string { return "colony_cb_" + name + "_salt" }

// Site statuses, as stored in the registry and read by the drop-in.
const (
	StatusInstalling = "installing"
	StatusActive     = "active"
	StatusFailed     = "failed"
	StatusDeleting   = "deleting"
)

// NormalizeHost lowercases a host, strips :port and a trailing dot, and
// validates it as an ASCII DNS name.
func NormalizeHost(host string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(host))
	if hh, _, err := net.SplitHostPort(h); err == nil {
		h = hh
	}
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > 253 {
		return "", errors.New("invalid host " + strconv.Quote(host))
	}
	for _, l := range strings.Split(h, ".") {
		if !labelRE.MatchString(l) {
			return "", errors.New("invalid host " + strconv.Quote(host))
		}
	}
	return h, nil
}
