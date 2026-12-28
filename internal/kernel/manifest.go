package kernel

import (
	"crypto/rand"
	"encoding/hex"
	"time"
)

// SiteManifest describes a site in a backup archive (site.json). It is shared
// by site, which produces and re-creates it, and backup, which stores it.
type SiteManifest struct {
	Name      string           `json:"name"`
	Codebase  string           `json:"codebase"`
	Domains   []ManifestDomain `json:"domains"`
	CreatedAt time.Time        `json:"created_at"`
	DB        string           `json:"db"` // engine of db.sql; "" (older archives) = DBMariaDB
	Status    string           `json:"-"`  // live status, not archived
}

type ManifestDomain struct {
	Host    string `json:"host"`
	Primary bool   `json:"primary"`
}

// RandomHex returns n random bytes, hex-encoded.
func RandomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b) // never fails (crypto/rand panics instead)
	return hex.EncodeToString(b)
}
