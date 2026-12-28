package kernel

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestValidateName(t *testing.T) {
	for name, ok := range map[string]bool{
		"ab": true, "my-site1": true, "a": false, "1ab": false, "Ab": false,
		"a_b": false, "": false, "a" + strings.Repeat("b", 30): true, "a" + strings.Repeat("b", 31): false,
	} {
		err := ValidateName(name)
		if (err == nil) != ok {
			t.Errorf("ValidateName(%q) = %v, want ok=%v", name, err, ok)
		}
	}
	if err := ValidateName("Bad"); err == nil || !strings.Contains(err.Error(), `"Bad"`) {
		t.Errorf("error should quote the name: %v", err)
	}
}

func TestNames(t *testing.T) {
	if SiteDB("my-site") != "site_my_site" || CodebaseUser("a-b-c") != "cb_a_b_c" {
		t.Error("db/user naming")
	}
	if CodebaseDBSecret("x-y") != "colony_cb_x-y_db" || CodebaseSaltSecret("x") != "colony_cb_x_salt" {
		t.Error("secret naming")
	}
}

func TestNormalizeHost(t *testing.T) {
	good := map[string]string{
		"Example.COM": "example.com", "\ta.b.c.\t": "a.b.c", "example.com:8080": "example.com", "localhost": "localhost",
	}
	for in, want := range good {
		got, err := NormalizeHost(in)
		if err != nil || got != want {
			t.Errorf("NormalizeHost(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	long := strings.Repeat("a.", 130) + "com"
	for _, in := range []string{"", ".", ":80", "a..b", "-a.com", "a-.com", "a_b.com", "bücher.de", long, strings.Repeat("a", 64) + ".com"} {
		if got, err := NormalizeHost(in); err == nil {
			t.Errorf("NormalizeHost(%q) = %q, want error", in, got)
		}
	}
}

func TestRandomHex(t *testing.T) {
	a, b := RandomHex(16), RandomHex(16)
	if len(a) != 32 || a == b {
		t.Errorf("got %q %q", a, b)
	}
	if RandomHex(0) != "" {
		t.Error("zero bytes")
	}
}

func TestConfigRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	in := Config{
		BaseDomain: "x.org", ACMEEmail: "a@x.org", DataDir: "/d", DB: DBPostgres,
		BackupRecipients: []string{"age1abc"},
	}
	if err := SaveConfig(p, in); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", fi.Mode())
	}
	got, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, in) {
		t.Errorf("got %+v want %+v", got, in)
	}
	// existing file with a looser mode is tightened
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := SaveConfig(p, in); err != nil {
		t.Fatal(err)
	}
	if fi, _ = os.Stat(p); fi.Mode().Perm() != 0o640 {
		t.Errorf("mode not tightened: %v", fi.Mode())
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("base_domain: a.org\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if c.DataDir != DefaultDataDir || c.DB != DBMariaDB || c.BaseDomain != "a.org" {
		t.Errorf("%+v", c)
	}
}

func TestConfigErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadConfig(filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("base_domain: [unclosed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(bad); err == nil {
		t.Error("invalid yaml accepted")
	}
	if err := SaveConfig(filepath.Join(dir, "nodir", "c.yaml"), Config{}); err == nil {
		t.Error("write into missing dir succeeded")
	}
}

func TestSaveConfigChmodError(t *testing.T) {
	want := errors.New("eperm")
	old := chmod
	chmod = func(string, fs.FileMode) error { return want }
	defer func() { chmod = old }()
	if err := SaveConfig(filepath.Join(t.TempDir(), "c.yaml"), Config{}); !errors.Is(err, want) {
		t.Errorf("got %v", err)
	}
}

func TestDatabase(t *testing.T) {
	for _, tc := range []struct {
		cfg  Config
		want Database
	}{
		{Config{DB: DBMariaDB}, Database{Engine: DBMariaDB, Host: StackDBHost, Port: 3306, User: "root", Image: Image("mariadb")}},
		{Config{DB: DBPostgres}, Database{Engine: DBPostgres, Host: StackDBHost, Port: 5432, User: "postgres", Image: Image("postgres")}},
		{
			Config{DB: DBPostgres, DBExternal: DBExternal{Host: "pg.example.com", User: "adm", CAFile: "/ca.pem"}},
			Database{Engine: DBPostgres, Host: "pg.example.com", Port: 5432, User: "adm", CAFile: "/ca.pem", Image: Image("postgres")},
		},
		{
			Config{DB: DBMariaDB, DBExternal: DBExternal{Host: "my", Port: 3307, User: "adm", Image: "mariadb:11.4"}},
			Database{Engine: DBMariaDB, Host: "my", Port: 3307, User: "adm", Image: "mariadb:11.4"},
		},
	} {
		got := tc.cfg.Database()
		if got != tc.want {
			t.Errorf("%+v:\n got %+v\nwant %+v", tc.cfg, got, tc.want)
		}
		if got.External() != (tc.cfg.DBExternal.Host != "") {
			t.Errorf("%+v: External() = %v", tc.cfg, got.External())
		}
	}
}

func TestParseProxies(t *testing.T) {
	got, err := ParseProxies([]string{"130.176.0.0/18, 10.1.2.3", "", "130.176.0.0/18", "2600:9000::/28,10.1.2.3"})
	want := []string{"130.176.0.0/18", "10.1.2.3/32", "2600:9000::/28"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ParseProxies = %v, %v; want %v", got, err, want)
	}
	if got, err := ParseProxies([]string{"10.0.0.9/8"}); err != nil || got[0] != "10.0.0.0/8" {
		t.Errorf("not masked: %v, %v", got, err)
	}
	if got, err := ParseProxies([]string{""}); err != nil || got != nil {
		t.Errorf("empty: %v, %v", got, err)
	}
	if _, err := ParseProxies([]string{"cloudfront"}); err == nil {
		t.Error("a name: want error")
	}
}

func TestImages(t *testing.T) {
	for n, repo := range map[string]string{
		"traefik":              "traefik:",
		"mariadb":              "mariadb:",
		"postgres":             "postgres:",
		"versitygw":            "versity/versitygw:",
		"azurite":              "azure-storage/azurite:",
		"dotnet-sdk":           "dotnet/sdk:",
		"markdownlint":         "markdownlint-cli2:",
		"hadolint":             "hadolint/hadolint:",
		"actionlint":           "rhysd/actionlint:",
		"shellcheck":           "koalaman/shellcheck:",
		"sqlfluff":             "sqlfluff/sqlfluff:",
		"editorconfig-checker": "mstruebing/editorconfig-checker:",
		"helm":                 "alpine/helm:",
	} {
		if img := Image(n); !strings.Contains(img, repo) || strings.HasSuffix(img, ":") {
			t.Errorf("Image(%q) = %q", n, img)
		}
	}
	if Image("nope") != "" {
		t.Error("unknown image")
	}
}

// The Helm chart pins Traefik apart (values.yaml); Dependabot bumps both.
func TestChartTraefikImage(t *testing.T) {
	b, err := os.ReadFile("../../deploy/helm/colony/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "\n  image: "+Image("traefik")+"\n") {
		t.Errorf("values.yaml traefik.image is not %s", Image("traefik"))
	}
}
