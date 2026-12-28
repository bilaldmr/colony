// Package backup archives a site (manifest, database dump, files) and
// restores it, under the same or a new name.
package backup

import "github.com/bilaldmr/colony/internal/kernel"

type Service struct {
	Sites   Sites
	Routes  Routes
	Dumps   Dumper
	Crypt   Crypt
	Storage Storage
	Lock    kernel.Locker
	DB      string // engine, recorded in and checked against the manifest
}

// derived are the top-level directories of a site's files that Drupal
// rebuilds, so they are not archived.
var derived = map[string]bool{"styles": true, "css": true, "js": true, "php": true}

// kinds are the site trees an archive holds, in archive order.
var kinds = []string{kernel.TreeFiles, kernel.TreePrivate}
