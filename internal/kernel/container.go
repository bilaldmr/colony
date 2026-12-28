package kernel

import (
	"path"
	"strconv"
	"strings"
	"time"
)

// The container contract: what a codebase's containers get, whichever
// orchestrator runs them (adapters/swarm). The drop-ins and the .NET library
// read these paths and variables: keep them in sync with runtimes/*.
const (
	CATarget      = "/etc/colony/db-ca.pem" // the database's CA bundle, public (0444)
	PrivateTarget = "/var/www/private"      // the sites' private directories (<site> inside)
	TempTarget    = "/var/www/tmp"          // the sites' temporary directories (<site> inside)
	HealthPath    = "/_colony/health"       // 200 from the drop-in once the container serves
	WebUser       = "33:33"                 // www-data: the web server after it drops root
)

// Mount is a codebase's directory of one kind (TreeFiles, TreePrivate,
// DirTemp): <kind>/<codebase> in the data directory, at Target in the
// container. Only the codebase's own directories are mounted.
type Mount struct{ Kind, Target string }

// Mounts are the directories of a codebase with runtime rt and docroot.
// Temporary files live outside the container: one outlives the request and
// the task (a config upload, then its import; a CLI job), whichever task
// serves the next request.
func Mounts(rt Runtime, docroot string) []Mount {
	return []Mount{
		{TreeFiles, path.Join(docroot, rt.Files)},
		{TreePrivate, PrivateTarget},
		{DirTemp, TempTarget},
	}
}

// DBEnv tells containers where the database is: the drop-in and the dump
// jobs read COLONY_DB_*, libpq (pdo_pgsql, psql) reads PG*.
func DBEnv(db Database) []string {
	driver := "mysql"
	if db.Engine == DBPostgres {
		driver = "pgsql"
	}
	env := []string{"COLONY_DB_HOST=" + db.Host, "COLONY_DB_PORT=" + strconv.Itoa(db.Port), "COLONY_DB_DRIVER=" + driver}
	if db.CAFile != "" {
		env = append(env, "COLONY_DB_CA="+CATarget, "PGSSLMODE=verify-full", "PGSSLROOTCERT="+CATarget)
	}
	return env
}

// CodebaseEnv is the environment of a codebase's containers: the codebase,
// the temporary directory, DBEnv, and the CDN ranges whose X-Forwarded-For
// the drop-in believes.
func CodebaseEnv(codebase string, db Database, trustedProxies []string) []string {
	env := append([]string{"COLONY_CODEBASE=" + codebase, "COLONY_TEMP_DIR=" + TempTarget}, DBEnv(db)...)
	if len(trustedProxies) > 0 {
		env = append(env, "COLONY_TRUSTED_PROXIES="+strings.Join(trustedProxies, ","))
	}
	return env
}

// CronLoop is the command of a codebase's cron container: every interval,
// rt's cron for each active site, then temporary files older than a day go
// (the application's cron leaves them alone unless it manages them). An
// orchestrator with scheduled jobs can run one round per job instead.
func CronLoop(rt Runtime, interval time.Duration) []string {
	return []string{"sh", "-c", `while :; do for h in $(` + strings.Join(rt.Hosts(), " ") + `); do ` +
		strings.Join(rt.Command(`https://"$h"`, rt.Cron()), " ") + ` || echo "cron failed: $h"; done; ` +
		`find ` + TempTarget + ` -mindepth 2 -mmin +1440 -delete 2>/dev/null; sleep ` +
		strconv.Itoa(int(interval/time.Second)) + `; done`}
}
