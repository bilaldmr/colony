// Package stack renders the base stack file deployed by `colony init`.
package stack

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"path"
	"strconv"
	"strings"
	"text/template"

	"github.com/bilaldmr/colony/internal/kernel"
)

//go:embed stack.yml.tmpl
var stackTmpl string

var tmpl = template.Must(template.New("stack").Funcs(template.FuncMap{
	"q":     func(s string) string { b, _ := json.Marshal(s); return string(b) }, // JSON strings are YAML strings
	"image": kernel.Image,
}).Parse(stackTmpl))

// StackParams are the inputs of the base stack.
type StackParams struct {
	DataDir     string // absolute host path, e.g. /srv/colony
	ACMEEmail   string
	DNSProvider string // "" = HTTP-01; "cloudflare" = DNS-01
	DB          string // "mariadb" or "postgres" (kernel.DBMariaDB, kernel.DBPostgres)
	DBImage     string // kernel.DBImage(DB)
	ExternalDB  bool   // a managed database: the stack has none
	// TrustedProxies are comma-separated CIDRs whose X-Forwarded-* Traefik
	// keeps; "" = none (Traefik replaces them).
	TrustedProxies string
}

func plain(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}

// RenderStack renders stack/stack.yml.tmpl.
func RenderStack(p StackParams) ([]byte, error) {
	if !plain(p.DataDir) || !path.IsAbs(p.DataDir) {
		return nil, errors.New("data dir " + strconv.Quote(p.DataDir) + " must be an absolute path without spaces")
	}
	p.DataDir = path.Clean(p.DataDir)
	if !plain(p.ACMEEmail) || !strings.Contains(p.ACMEEmail, "@") {
		return nil, errors.New("invalid ACME email " + strconv.Quote(p.ACMEEmail))
	}
	if p.TrustedProxies != "" && !plain(p.TrustedProxies) {
		return nil, errors.New("invalid trusted proxies " + strconv.Quote(p.TrustedProxies))
	}
	switch p.DNSProvider {
	case "", "cloudflare":
	default:
		return nil, errors.New("unsupported --dns-provider " + p.DNSProvider + ": v1 supports only cloudflare, see docs/getting-started.md")
	}
	switch p.DB {
	case "mariadb", "postgres":
	default:
		return nil, errors.New("unsupported --db " + strconv.Quote(p.DB) + ": use mariadb or postgres")
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, p); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
