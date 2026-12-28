package stack

import (
	"strings"
	"testing"
	"text/template"

	"github.com/bilaldmr/colony/internal/kernel"
	"gopkg.in/yaml.v3"
)

func params() StackParams {
	return StackParams{DataDir: "/srv/colony/", ACMEEmail: "ops@example.org", DB: "mariadb", DBImage: "mariadb:11.8.10"}
}

func TestRenderStack(t *testing.T) {
	out, err := RenderStack(params())
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `"--certificatesresolvers.le.acme.email=ops@example.org"`) {
		t.Error("email missing")
	}
	if !strings.Contains(s, "httpchallenge") || strings.Contains(s, "dnschallenge") || strings.Contains(s, "colony_dns_token") {
		t.Error("HTTP-01 expected without a DNS provider")
	}
	if !strings.Contains(s, "/srv/colony/") || strings.Contains(s, "/srv/colony//") {
		t.Error("data dir not cleaned")
	}
	if strings.Contains(s, "trustedips") {
		t.Error("trusted proxies without --trusted-proxy")
	}

	p := params()
	p.DNSProvider, p.DB = "cloudflare", "postgres"
	out, err = RenderStack(p)
	if err != nil {
		t.Fatal(err)
	}
	s = string(out)
	if !strings.Contains(s, "dnschallenge.provider=cloudflare") || !strings.Contains(s, "colony_dns_token") || strings.Contains(s, "httpchallenge") {
		t.Error("DNS-01 expected with cloudflare")
	}

	p = params()
	p.TrustedProxies = "130.176.0.0/18,10.1.2.3/32"
	out, err = RenderStack(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range []string{"web", "websecure"} {
		if !strings.Contains(string(out), `"--entrypoints.`+ep+`.forwardedheaders.trustedips=130.176.0.0/18,10.1.2.3/32"`) {
			t.Errorf("%s: trusted proxies missing", ep)
		}
	}
	p.TrustedProxies = "1.2.3.4/32 x"
	if _, err := RenderStack(p); err == nil {
		t.Error("spaces in trusted proxies: want error")
	}
}

// Every combination renders valid YAML; a managed database means no db
// service, volume or root secret in the stack.
func TestRenderStackShape(t *testing.T) {
	for _, dns := range []string{"", "cloudflare"} {
		for _, ext := range []bool{false, true} {
			p := params()
			p.DNSProvider, p.ExternalDB = dns, ext
			out, err := RenderStack(p)
			if err != nil {
				t.Fatal(err)
			}
			var doc struct {
				Services map[string]struct{ Image string }
				Volumes  map[string]any
				Secrets  map[string]any
			}
			if err := yaml.Unmarshal(out, &doc); err != nil {
				t.Fatalf("dns=%q external=%v: %v\n%s", dns, ext, err, out)
			}
			_, hasDB := doc.Services["db"]
			_, hasVol := doc.Volumes["db"]
			_, hasRoot := doc.Secrets["colony_db_root"]
			_, hasDNS := doc.Secrets["colony_dns_token"]
			if hasDB == ext || hasVol == ext || hasRoot == ext || hasDNS != (dns != "") {
				t.Errorf("dns=%q external=%v: db=%v volume=%v root=%v dns=%v", dns, ext, hasDB, hasVol, hasRoot, hasDNS)
			}
			if img := doc.Services["traefik"].Image; img == "" || img != kernel.Image("traefik") {
				t.Errorf("traefik image %q", img)
			}
			if !ext && doc.Services["db"].Image != "mariadb:11.8.10" {
				t.Errorf("db image %q", doc.Services["db"].Image)
			}
		}
	}
}

func TestRenderStackQuotesEmail(t *testing.T) {
	p := params()
	p.ACMEEmail = `a"b@x.org`
	out, err := RenderStack(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `acme.email=a\"b@x.org"`) {
		t.Error("email not JSON-quoted")
	}
}

func TestRenderStackInvalid(t *testing.T) {
	tests := []struct {
		name string
		mod  func(*StackParams)
		want string
	}{
		{"empty dir", func(p *StackParams) { p.DataDir = "" }, "data dir"},
		{"relative dir", func(p *StackParams) { p.DataDir = "srv/colony" }, "data dir"},
		{"space in dir", func(p *StackParams) { p.DataDir = "/srv/my colony" }, "data dir"},
		{"del in dir", func(p *StackParams) { p.DataDir = "/srv/\x7f" }, "data dir"},
		{"empty email", func(p *StackParams) { p.ACMEEmail = "" }, "ACME email"},
		{"no at", func(p *StackParams) { p.ACMEEmail = "nope" }, "ACME email"},
		{"newline email", func(p *StackParams) { p.ACMEEmail = "a@b\nc" }, "ACME email"},
		{"dns", func(p *StackParams) { p.DNSProvider = "route53" }, "--dns-provider"},
		{"db", func(p *StackParams) { p.DB = "sqlite" }, "--db"},
		{"empty db", func(p *StackParams) { p.DB = "" }, "--db"},
	}
	for _, tc := range tests {
		p := params()
		tc.mod(&p)
		out, err := RenderStack(p)
		if err == nil || !strings.Contains(err.Error(), tc.want) || out != nil {
			t.Errorf("%s: out=%q err=%v", tc.name, out, err)
		}
	}
}

func TestRenderStackTemplateError(t *testing.T) {
	old := tmpl
	tmpl = template.Must(template.New("bad").Parse("{{.Missing}}"))
	defer func() { tmpl = old }()
	if out, err := RenderStack(params()); err == nil || out != nil {
		t.Errorf("out=%q err=%v", out, err)
	}
}
