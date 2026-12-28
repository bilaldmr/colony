package kernel

import (
	"errors"
	"slices"
	"strconv"
)

// Runtimes a codebase can run; "" means RuntimeDrupal.
const (
	RuntimeDrupal    = "drupal"
	RuntimeWordPress = "wordpress"
	RuntimeDotnet    = "dotnet"
)

// Runtime is what Colony needs to know about an application: its CLI, where
// its public files and drop-in live, and the CLI arguments of each step of a
// site's life. The drop-ins (and the .NET library) are in runtimes/<name>.
type Runtime struct {
	Name    string
	Tool    string   // the CLI the image ships
	CLI     string   // the colony command that runs it: colony <CLI> SITE -- ARGS
	Files   string   // public files directory, relative to the docroot
	DropIn  string   // the drop-in's path in the containers; "" for none (.NET)
	Docroot string   // default docroot
	Port    int      // default HTTP port inside the container
	Engines []string // database engines it runs on

	// InDocroot: the containers start in the docroot. WP-CLI finds the
	// application from there; Drupal's installer resolves ./sites from it.
	InDocroot bool

	uri string // the CLI's site URL flag

	cacheClear, cron, hosts []string
}

var runtimes = map[string]Runtime{
	RuntimeDrupal: {
		Name: RuntimeDrupal, Tool: "drush", CLI: "drush", Files: "sites/default/files",
		DropIn: "/etc/colony/colony.settings.php", Docroot: "/var/www/html/web", Port: 80,
		Engines: []string{DBMariaDB, DBPostgres}, uri: "--uri", InDocroot: true,
		cacheClear: []string{"cache:rebuild"}, cron: []string{"cron"},
		hosts: []string{"php", "/etc/colony/colony.settings.php", "hosts"},
	},
	RuntimeWordPress: {
		Name: RuntimeWordPress, Tool: "wp", CLI: "wp", Files: "wp-content/uploads",
		DropIn: "/etc/colony/colony-wp-config.php", Docroot: "/var/www/html", Port: 80,
		// WordPress runs on MySQL/MariaDB only.
		Engines: []string{DBMariaDB}, uri: "--url", InDocroot: true,
		cacheClear: []string{"cache", "flush"}, cron: []string{"cron", "event", "run", "--due-now"},
		hosts: []string{"php", "/etc/colony/colony-wp-config.php", "hosts"},
	},
	// An ASP.NET Core application with the Colony library
	// (runtimes/dotnet): colony-app is its CLI, the verbs are the library's.
	RuntimeDotnet: {
		Name: RuntimeDotnet, Tool: "colony-app", CLI: "app", Files: "files",
		Docroot: "/app/wwwroot", Port: 8080,
		Engines: []string{DBMariaDB, DBPostgres}, uri: "--url",
		cacheClear: []string{"cache-clear"}, cron: []string{"cron"},
		hosts: []string{"colony-app", "hosts"},
	},
}

// RuntimeNamed returns the runtime called name ("" is RuntimeDrupal).
func RuntimeNamed(name string) (Runtime, error) {
	if name == "" {
		name = RuntimeDrupal
	}
	r, ok := runtimes[name]
	if !ok {
		return Runtime{}, errors.New("unknown runtime " + strconv.Quote(name) + ": drupal, wordpress or dotnet")
	}
	return r, nil
}

// Supports reports whether the runtime runs on database engine.
func (r Runtime) Supports(engine string) bool { return slices.Contains(r.Engines, engine) }

// Command is the CLI invocation of args against the site at url.
func (r Runtime) Command(url string, args []string) []string {
	return append([]string{r.Tool, r.uri + "=" + url}, args...)
}

// Install installs a site whose primary host is host, with user admin.
// profile and existingConfig are Drupal's.
func (r Runtime) Install(site, host, password, profile string, existingConfig bool) []string {
	if r.Name == RuntimeDotnet {
		return []string{"install", "--title=" + site, "--admin-password=" + password}
	}
	if r.Name == RuntimeWordPress {
		return []string{
			"core", "install", "--url=https://" + host, "--title=" + site, "--admin_user=admin",
			"--admin_password=" + password, "--admin_email=admin@" + host, "--skip-email",
		}
	}
	if profile == "" {
		profile = "standard"
	}
	args := []string{"site:install", profile, "--site-name=" + site, "--account-name=admin", "--account-pass=" + password, "-y"}
	if existingConfig {
		args = append(args, "--existing-config")
	}
	return args
}

// Update brings a site up to the code of a new image, one command per
// step. skipConfig (Drupal) leaves configuration alone.
func (r Runtime) Update(skipConfig bool) [][]string {
	switch {
	case r.Name == RuntimeDotnet:
		return [][]string{{"migrate"}}
	case r.Name == RuntimeWordPress:
		return [][]string{{"core", "update-db"}, {"cache", "flush"}}
	case skipConfig:
		return [][]string{{"updatedb", "-y"}, {"cache:rebuild"}}
	}
	return [][]string{{"deploy", "-y"}}
}

// Maintenance switches maintenance mode; nil if the runtime cannot.
func (r Runtime) Maintenance(on bool) []string {
	if r.Name != RuntimeDrupal {
		// ponytail: wp maintenance-mode writes .maintenance into the job's own
		// container, not the web service's; needs a switch in the drop-in
		// (and in the .NET library).
		return nil
	}
	v := "0"
	if on {
		v = "1"
	}
	return []string{"state:set", "system.maintenance_mode", v, "--input-format=integer"}
}

// CacheClear empties a site's caches.
func (r Runtime) CacheClear() []string { return r.cacheClear }

// Cron runs a site's due jobs.
func (r Runtime) Cron() []string { return r.cron }

// Hosts prints the primary hosts of the codebase's active sites, one per
// line (the cron loop's list).
func (r Runtime) Hosts() []string { return r.hosts }
