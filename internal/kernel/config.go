package kernel

import (
	"errors"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	DefaultConfigPath = "/etc/colony/config.yaml"
	DefaultDataDir    = "/srv/colony"
)

// Database engines; an empty Config.DB means DBMariaDB.
const (
	DBMariaDB  = "mariadb"
	DBPostgres = "postgres"
)

type Config struct {
	BaseDomain  string `yaml:"base_domain"`
	ACMEEmail   string `yaml:"acme_email"`
	DNSProvider string `yaml:"dns_provider"`
	DataDir     string `yaml:"data_dir"`
	DB          string `yaml:"db"` // DBMariaDB or DBPostgres, chosen at init and fixed afterwards
	// BackupRecipients are the age public keys archives are sealed to. Their
	// identities (private keys) stay off the host: a leaked backups/ is unreadable.
	BackupRecipients []string `yaml:"backup_recipients"`
	// DBExternal points colony at a managed database (RDS, Cloud SQL, Azure
	// Database) instead of the stack's; zero means the stack's. Its admin
	// password is in the root-only db_root file, never here.
	DBExternal DBExternal `yaml:"db_external,omitempty"`
	// BackupS3 keeps archives in a bucket instead of <DataDir>/backups. Its
	// credentials are in their own root-only file, never here.
	BackupS3 BackupS3 `yaml:"backup_s3,omitempty"`
	// BackupAzure does the same in an Azure Blob Storage container.
	BackupAzure BackupAzure `yaml:"backup_azure,omitempty"`
	// TrustedProxies are the networks (CIDR) of a CDN or proxy in front of
	// Traefik whose X-Forwarded-For is believed, so applications see the
	// visitor's address instead of the proxy's.
	TrustedProxies []string `yaml:"trusted_proxies,omitempty"`
	// Kubernetes runs the codebases on a cluster (adapters/k8s) instead of
	// Swarm; the Helm chart writes it. Zero means Swarm.
	Kubernetes Kubernetes `yaml:"kubernetes,omitempty"`
}

// ParseProxies normalizes --trusted-proxy values: CIDRs or addresses,
// comma-separated or repeated, as masked prefixes without duplicates.
func ParseProxies(vals []string) ([]string, error) {
	var out []string
	for _, v := range vals {
		for f := range strings.SplitSeq(v, ",") {
			f = strings.TrimSpace(f)
			if f == "" {
				continue
			}
			p, err := netip.ParsePrefix(f)
			if err != nil {
				a, aerr := netip.ParseAddr(f)
				if aerr != nil {
					return nil, errors.New("trusted proxy " + strconv.Quote(f) + " is not a CIDR or an IP address")
				}
				p = netip.PrefixFrom(a, a.BitLen())
			}
			if s := p.Masked().String(); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// chmod is a seam for a failure that cannot be provoked on a real filesystem.
var chmod = os.Chmod

// DBExternal is a database server outside the stack.
type DBExternal struct {
	Host   string `yaml:"host"`
	Port   int    `yaml:"port,omitempty"`    // the engine's default
	User   string `yaml:"user"`              // admin user: creates databases and users
	CAFile string `yaml:"ca_file,omitempty"` // CA bundle to verify the server's TLS certificate
	Image  string `yaml:"image,omitempty"`   // client tools for dump jobs; DBImage by default
	Auth   string `yaml:"auth,omitempty"`    // "" (the password in db_root) or DBAuthAWSIAM
}

// DBAuthAWSIAM signs in with short-lived RDS IAM tokens: no password anywhere.
const DBAuthAWSIAM = "aws-iam"

// StackDBHost is the stack's database on network colony-db.
const StackDBHost = "db"

// DBImage is the image of the stack's database, also the client tools of
// dump jobs. The stack template uses the same images.
func DBImage(engine string) string {
	if engine == DBPostgres {
		return Image("postgres")
	}
	return Image("mariadb")
}

// Database is where colony and the sites reach the database server.
type Database struct {
	Engine string // DBMariaDB or DBPostgres
	Host   string // StackDBHost: the stack's
	Port   int
	User   string // the admin user
	CAFile string // host path; "" = TLS without server verification (or none)
	Image  string // client tools for dump jobs
	Auth   string // "" or DBAuthAWSIAM
}

// External reports a server outside the stack.
func (d Database) External() bool { return d.Host != StackDBHost }

// Database resolves the database server of c, with defaults filled in.
func (c Config) Database() Database {
	d := Database{Engine: c.DB, Host: StackDBHost, Port: 3306, User: "root", Image: DBImage(c.DB)}
	if c.DB == DBPostgres {
		d.Port, d.User = 5432, "postgres"
	}
	x := c.DBExternal
	if x.Host == "" {
		return d
	}
	d.Host, d.User, d.CAFile, d.Auth = x.Host, x.User, x.CAFile, x.Auth
	if x.Port != 0 {
		d.Port = x.Port
	}
	if x.Image != "" {
		d.Image = x.Image
	}
	return d
}

// BackupS3 is an S3-compatible bucket for backup archives; zero means none.
type BackupS3 struct {
	Endpoint string `yaml:"endpoint"`         // https://s3.eu-central-1.amazonaws.com
	Region   string `yaml:"region,omitempty"` // optional for most providers
	Bucket   string `yaml:"bucket"`
	Prefix   string `yaml:"prefix,omitempty"` // key prefix, e.g. prod
}

// Kubernetes is the namespace the codebases run in and the ReadWriteMany
// claim mounted at the data directory, which their containers mount too.
type Kubernetes struct {
	Namespace string `yaml:"namespace"`
	Claim     string `yaml:"claim"`
}

// BackupAzure is an Azure Blob Storage container for backup archives; zero means none.
type BackupAzure struct {
	Account   string `yaml:"account"`
	Container string `yaml:"container"`
	Prefix    string `yaml:"prefix,omitempty"`   // name prefix, e.g. prod
	Endpoint  string `yaml:"endpoint,omitempty"` // default https://<account>.blob.core.windows.net/
}

func LoadConfig(path string) (Config, error) {
	var c Config
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		return c, err
	}
	if c.DataDir == "" {
		c.DataDir = DefaultDataDir
	}
	if c.DB == "" {
		c.DB = DBMariaDB
	}
	return c, nil
}

func SaveConfig(path string, c Config) error {
	b, _ := yaml.Marshal(c) // a struct of strings cannot fail to marshal
	if err := os.WriteFile(path, b, 0o640); err != nil {
		return err
	}
	return chmod(path, 0o640) // WriteFile mode is subject to umask and ignored for existing files
}
