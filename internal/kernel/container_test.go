package kernel

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestContainerContract(t *testing.T) {
	rt, _ := RuntimeNamed(RuntimeDrupal)
	if got := Mounts(rt, "/var/www/html/web"); !slices.Equal(got, []Mount{
		{TreeFiles, "/var/www/html/web/sites/default/files"}, {TreePrivate, PrivateTarget}, {DirTemp, TempTarget},
	}) {
		t.Errorf("Mounts = %v", got)
	}
	db := Database{Engine: DBPostgres, Host: "pg", Port: 5432, CAFile: "/ca.pem"}
	want := []string{
		"COLONY_CODEBASE=shop", "COLONY_TEMP_DIR=/var/www/tmp", "COLONY_DB_HOST=pg", "COLONY_DB_PORT=5432",
		"COLONY_DB_DRIVER=pgsql", "COLONY_DB_CA=" + CATarget, "PGSSLMODE=verify-full", "PGSSLROOTCERT=" + CATarget,
	}
	if got := CodebaseEnv("shop", db, nil); !slices.Equal(got, want) {
		t.Errorf("CodebaseEnv = %v", got)
	}
	got := CodebaseEnv("shop", Database{Engine: DBMariaDB, Host: "db", Port: 3306}, []string{"130.176.0.0/18", "10.1.2.3/32"})
	if got[4] != "COLONY_DB_DRIVER=mysql" || got[len(got)-1] != "COLONY_TRUSTED_PROXIES=130.176.0.0/18,10.1.2.3/32" {
		t.Errorf("CodebaseEnv with proxies = %v", got)
	}
	loop := CronLoop(rt, 90*time.Second)[2]
	if !strings.Contains(loop, `drush --uri=https://"$h" cron`) || !strings.Contains(loop, "sleep 90;") || !strings.Contains(loop, "find "+TempTarget) {
		t.Errorf("CronLoop = %s", loop)
	}
}
