package swarm

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/mount"
	swarmtypes "github.com/moby/moby/api/types/swarm"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel"
)

var (
	drupalRT, _ = kernel.RuntimeNamed(kernel.RuntimeDrupal)
	wpRT, _     = kernel.RuntimeNamed(kernel.RuntimeWordPress)
	dotnetRT, _ = kernel.RuntimeNamed(kernel.RuntimeDotnet)
)

func testRefs() Refs {
	return Refs{
		RegistryRO: Ref{ID: "rid", Name: "colony_registry_ro"},
		DB:         Ref{ID: "did", Name: "colony_cb_shop_db"},
		Salt:       Ref{ID: "sid", Name: "colony_cb_shop_salt"},
		Settings:   Ref{ID: "cfg", Name: "colony_settings_abc"},
		Apps: []*swarmtypes.SecretReference{{
			SecretID: "a1", SecretName: appPrefix + "x",
			File: &swarmtypes.SecretReferenceFileTarget{Name: "colony_app._.KEY"},
		}},
	}
}

func TestNames(t *testing.T) {
	if webName("shop") != "colony-cb-shop" || cronName("shop") != "colony-cron-shop" {
		t.Errorf("names: %s %s", webName("shop"), cronName("shop"))
	}
	a, b := settingsConfigName([]byte("a")), settingsConfigName([]byte("b"))
	if !strings.HasPrefix(a, "colony_settings_") || len(a) != len("colony_settings_")+12 || a == b {
		t.Errorf("settingsConfigName: %q %q", a, b)
	}
	if a != settingsConfigName([]byte("a")) {
		t.Error("settingsConfigName is not stable")
	}
	if appTarget("", "KEY") != "colony_app._.KEY" || appTarget("s1", "KEY") != "colony_app.s1.KEY" {
		t.Error("appTarget")
	}
}

func TestCodebaseServiceSpec(t *testing.T) {
	spec := codebaseServiceSpec(codebase.Spec{Name: "shop", Image: "reg/shop:1"}, testRefs(), pgDB, nil, "/data")
	if spec.Name != "colony-cb-shop" || spec.Labels[labelCodebase] != "shop" || spec.Labels[labelRuntime] != "drupal" || spec.TaskTemplate.ContainerSpec.Dir != "/var/www/html/web" {
		t.Errorf("annotations: %+v", spec.Annotations)
	}
	cs := spec.TaskTemplate.ContainerSpec
	if cs.Image != "reg/shop:1" || cs.Labels[labelCodebase] != "shop" {
		t.Errorf("image/labels: %s %v", cs.Image, cs.Labels)
	}
	wantEnv := []string{"COLONY_CODEBASE=shop", "COLONY_TEMP_DIR=/var/www/tmp", "COLONY_DB_HOST=db", "COLONY_DB_PORT=5432", "COLONY_DB_DRIVER=pgsql"}
	if !reflect.DeepEqual(cs.Env, wantEnv) {
		t.Errorf("env: %v", cs.Env)
	}
	var names []string
	for _, s := range cs.Secrets {
		names = append(names, s.SecretName)
		if s.SecretName != appPrefix+"x" && (s.File.UID != "33" || s.File.GID != "33" || s.File.Mode != 0o400 || s.File.Name != s.SecretName) {
			t.Errorf("secret target: %+v", s.File)
		}
	}
	if !reflect.DeepEqual(names, []string{"colony_registry_ro", "colony_cb_shop_db", "colony_cb_shop_salt", appPrefix + "x"}) {
		t.Errorf("secrets: %v", names)
	}
	if len(cs.Configs) != 1 || cs.Configs[0].ConfigID != "cfg" || cs.Configs[0].File.Name != drupalRT.DropIn || cs.Configs[0].File.Mode != 0o444 {
		t.Errorf("configs: %+v", cs.Configs)
	}
	wantMounts := []mount.Mount{
		{Type: mount.TypeBind, Source: "/data/files/shop", Target: "/var/www/html/web/sites/default/files"},
		{Type: mount.TypeBind, Source: "/data/private/shop", Target: "/var/www/private"},
		{Type: mount.TypeBind, Source: "/data/tmp/shop", Target: "/var/www/tmp"},
	}
	if !reflect.DeepEqual(cs.Mounts, wantMounts) {
		t.Errorf("mounts: %+v", cs.Mounts)
	}
	if got := strings.Join(cs.Healthcheck.Test, " "); got != "CMD curl -fsS http://localhost:80/_colony/health" {
		t.Errorf("healthcheck: %s", got)
	}
	if !reflect.DeepEqual(spec.TaskTemplate.Networks, []swarmtypes.NetworkAttachmentConfig{{Target: netEdge}, {Target: netDB}}) {
		t.Errorf("networks: %+v", spec.TaskTemplate.Networks)
	}
	if spec.Mode.Replicated == nil || *spec.Mode.Replicated.Replicas != 1 {
		t.Errorf("mode: %+v", spec.Mode)
	}
	uc := spec.UpdateConfig
	if uc.Order != swarmtypes.UpdateOrderStartFirst || uc.FailureAction != swarmtypes.UpdateFailureActionRollback || uc.Parallelism != 1 || uc.Monitor != 30*time.Second {
		t.Errorf("update config: %+v", uc)
	}
	if spec.RollbackConfig.Order != swarmtypes.UpdateOrderStartFirst {
		t.Errorf("rollback config: %+v", spec.RollbackConfig)
	}

	custom := codebaseServiceSpec(codebase.Spec{Name: "b", Docroot: "/app/docroot", Port: 8080}, Refs{}, myDB, nil, "/data")
	cs = custom.TaskTemplate.ContainerSpec
	if cs.Mounts[0].Target != "/app/docroot/sites/default/files" || !strings.Contains(cs.Healthcheck.Test[3], ":8080/") {
		t.Errorf("custom docroot/port: %+v %v", cs.Mounts, cs.Healthcheck.Test)
	}
}

func TestWordPressSpecs(t *testing.T) {
	s := codebase.Spec{Name: "wp", Image: "wp:1", Runtime: wpRT}
	web := codebaseServiceSpec(s, testRefs(), myDB, nil, "/data")
	cs := web.TaskTemplate.ContainerSpec
	if web.Labels[labelRuntime] != "wordpress" || cs.Dir != "/var/www/html" || cs.Mounts[0].Target != "/var/www/html/wp-content/uploads" ||
		cs.Configs[0].File.Name != "/etc/colony/colony-wp-config.php" {
		t.Errorf("web: %+v %+v", web.Labels, cs)
	}
	cron := cronServiceSpec(s, testRefs(), myDB, nil, "/data").TaskTemplate.ContainerSpec.Command[2]
	if !strings.Contains(cron, `for h in $(php /etc/colony/colony-wp-config.php hosts); do wp --url=https://"$h" cron event run --due-now || echo`) {
		t.Errorf("cron: %s", cron)
	}
	if rt := runtimeOf(map[string]string{labelRuntime: "nope"}); rt.Name != "drupal" {
		t.Errorf("unknown label: %s", rt.Name)
	}
}

func TestDotnetSpecs(t *testing.T) {
	s := codebase.Spec{Name: "net", Image: "net:1", Runtime: dotnetRT}
	refs := testRefs()
	refs.DBCA = Ref{ID: "ca", Name: "colony_db_ca_x"}
	cs := codebaseServiceSpec(s, refs, myDB, nil, "/data").TaskTemplate.ContainerSpec
	if len(cs.Configs) != 1 || cs.Configs[0].File.Name != kernel.CATarget || cs.Mounts[0].Target != "/app/wwwroot/files" ||
		!strings.Contains(cs.Healthcheck.Test[3], ":8080/") || cs.Dir != "" {
		t.Errorf("web: %+v", cs)
	}
	cron := cronServiceSpec(s, testRefs(), myDB, nil, "/data").TaskTemplate.ContainerSpec.Command[2]
	if !strings.Contains(cron, `for h in $(colony-app hosts); do colony-app --url=https://"$h" cron || echo`) {
		t.Errorf("cron: %s", cron)
	}
}

func TestCronServiceSpec(t *testing.T) {
	spec := cronServiceSpec(codebase.Spec{Name: "shop", Image: "img"}, testRefs(), myDB, nil, "/data")
	cs := spec.TaskTemplate.ContainerSpec
	if cs.User != "33:33" {
		t.Errorf("cron user %q, want www-data", cs.User)
	}
	if spec.Name != "colony-cron-shop" || cs.Healthcheck != noHealth {
		t.Errorf("name/health: %s %+v", spec.Name, cs.Healthcheck)
	}
	if len(cs.Command) != 3 || !strings.Contains(cs.Command[2], "sleep 900;") || !strings.Contains(cs.Command[2], "php "+drupalRT.DropIn+" hosts); do drush --uri=https://\"$h\" cron ||") {
		t.Errorf("command: %v", cs.Command)
	}
	if !reflect.DeepEqual(spec.TaskTemplate.Networks, []swarmtypes.NetworkAttachmentConfig{{Target: netDB}}) {
		t.Errorf("networks: %+v", spec.TaskTemplate.Networks)
	}
	if !strings.Contains(cs.Command[2], "; find /var/www/tmp -mindepth 2 -mmin +1440 -delete 2>/dev/null; sleep") {
		t.Errorf("temp cleanup: %v", cs.Command)
	}
	if len(cs.Secrets) != 4 || len(cs.Mounts) != 3 {
		t.Errorf("cron lost secrets or mounts: %d %d", len(cs.Secrets), len(cs.Mounts))
	}
	spec = cronServiceSpec(codebase.Spec{Name: "shop", CronInterval: 90 * time.Second}, Refs{}, myDB, nil, "/data")
	if !strings.Contains(spec.TaskTemplate.ContainerSpec.Command[2], "sleep 90;") {
		t.Errorf("interval: %v", spec.TaskTemplate.ContainerSpec.Command)
	}
}

func checkJob(t *testing.T, spec swarmtypes.ServiceSpec) {
	t.Helper()
	if !strings.HasPrefix(spec.Name, "colony-job-") || len(spec.Name) != len("colony-job-")+12 {
		t.Errorf("job name: %s", spec.Name)
	}
	j := spec.Mode.ReplicatedJob
	if spec.Mode.Replicated != nil || j == nil || *j.MaxConcurrent != 1 || *j.TotalCompletions != 1 {
		t.Errorf("job mode: %+v", spec.Mode)
	}
	if spec.TaskTemplate.RestartPolicy.Condition != swarmtypes.RestartPolicyConditionNone {
		t.Errorf("restart: %+v", spec.TaskTemplate.RestartPolicy)
	}
	if h := spec.TaskTemplate.ContainerSpec.Healthcheck; h == nil || !reflect.DeepEqual(h.Test, []string{"NONE"}) {
		t.Errorf("health: %+v", spec.TaskTemplate.ContainerSpec.Healthcheck)
	}
	if spec.UpdateConfig != nil || spec.RollbackConfig != nil || spec.EndpointSpec != nil {
		t.Error("job keeps update/rollback/endpoint config")
	}
}

func TestCLIJobSpec(t *testing.T) {
	base := codebaseServiceSpec(codebase.Spec{Name: "shop", Image: "img"}, testRefs(), myDB, nil, "/data")
	base.TaskTemplate.ContainerSpec.Args = []string{"old"}
	base.EndpointSpec = &swarmtypes.EndpointSpec{}
	spec := cliJobSpec(base, []string{"drush", "--uri=https://a.example", "status", "--format=json"})
	checkJob(t, spec)
	cs := spec.TaskTemplate.ContainerSpec
	if cs.User != "33:33" || base.TaskTemplate.ContainerSpec.User != "" {
		t.Errorf("drush user %q (web %q), want www-data for drush only", cs.User, base.TaskTemplate.ContainerSpec.User)
	}
	if !reflect.DeepEqual(cs.Command, []string{"drush", "--uri=https://a.example", "status", "--format=json"}) || cs.Args != nil {
		t.Errorf("command/args: %v %v", cs.Command, cs.Args)
	}
	if cs.Image != "img" || len(cs.Secrets) != 4 || spec.Labels[labelCodebase] != "shop" {
		t.Errorf("template not kept: %+v", cs)
	}
	// base is not modified
	if base.Name != "colony-cb-shop" || base.TaskTemplate.ContainerSpec.Command != nil || base.TaskTemplate.ContainerSpec.Args[0] != "old" ||
		base.UpdateConfig == nil || base.EndpointSpec == nil || base.TaskTemplate.RestartPolicy != nil || base.TaskTemplate.ContainerSpec.Healthcheck == noHealth {
		t.Errorf("base modified: %+v", base)
	}
	spec.Labels["x"] = "y"
	if _, ok := base.Labels["x"]; ok {
		t.Error("labels shared with base")
	}
}

func TestDBEnv(t *testing.T) {
	db := kernel.Database{Engine: kernel.DBMariaDB, Host: "my.example.com", Port: 3307, CAFile: "/etc/colony/ca.pem"}
	want := []string{
		"COLONY_DB_HOST=my.example.com", "COLONY_DB_PORT=3307", "COLONY_DB_DRIVER=mysql",
		"COLONY_DB_CA=" + kernel.CATarget, "PGSSLMODE=verify-full", "PGSSLROOTCERT=" + kernel.CATarget,
	}
	if got := kernel.DBEnv(db); !reflect.DeepEqual(got, want) {
		t.Errorf("DBEnv = %v", got)
	}
	// The CA bundle is mounted next to the drop-in, for every service.
	spec := codebaseServiceSpec(codebase.Spec{Name: "shop"}, Refs{Settings: Ref{ID: "s"}, DBCA: Ref{ID: "ca", Name: "colony_db_ca_x"}}, db, nil, "/data")
	c := spec.TaskTemplate.ContainerSpec.Configs
	if len(c) != 2 || c[1].ConfigID != "ca" || c[1].File.Name != kernel.CATarget || c[1].File.Mode != 0o444 {
		t.Errorf("configs: %+v", c)
	}
}

func TestDBJobSpec(t *testing.T) {
	db := kernel.Config{DB: kernel.DBMariaDB}.Database()
	db.Image = "mariadb:11"
	spec := dbJobSpec(db, DBRefs{Root: Ref{ID: "r", Name: "colony_db_root"}}, "/data", []string{"mysqldump"})
	checkJob(t, spec)
	cs := spec.TaskTemplate.ContainerSpec
	if cs.Image != "mariadb:11" || !reflect.DeepEqual(cs.Command, []string{"mysqldump"}) {
		t.Errorf("image/command: %s %v", cs.Image, cs.Command)
	}
	if !reflect.DeepEqual(cs.Env, []string{"COLONY_DB_HOST=db", "COLONY_DB_PORT=3306", "COLONY_DB_DRIVER=mysql", "COLONY_DB_USER=root"}) {
		t.Errorf("env: %v", cs.Env)
	}
	if len(cs.Secrets) != 1 || cs.Secrets[0].SecretID != "r" || cs.Secrets[0].File.UID != "0" || cs.Secrets[0].File.Name != "colony_db_root" {
		t.Errorf("secrets: %+v", cs.Secrets)
	}
	if !reflect.DeepEqual(cs.Mounts, []mount.Mount{{Type: mount.TypeBind, Source: "/data/backups", Target: "/backups"}}) {
		t.Errorf("mounts: %+v", cs.Mounts)
	}
	if !reflect.DeepEqual(spec.TaskTemplate.Placement.Constraints, []string{"node.role == manager"}) ||
		!reflect.DeepEqual(spec.TaskTemplate.Networks, []swarmtypes.NetworkAttachmentConfig{{Target: netDB}}) {
		t.Errorf("placement/networks: %+v %+v", spec.TaskTemplate.Placement, spec.TaskTemplate.Networks)
	}
}

func TestWithAppRefs(t *testing.T) {
	refs := []*swarmtypes.SecretReference{{SecretName: "colony_registry_ro"}, {SecretName: appPrefix + "old"}, {SecretName: "colony_cb_x_db"}}
	app := []*swarmtypes.SecretReference{{SecretName: appPrefix + "new"}}
	var got []string
	for _, r := range withAppRefs(refs, app) {
		got = append(got, r.SecretName)
	}
	if !reflect.DeepEqual(got, []string{"colony_registry_ro", "colony_cb_x_db", appPrefix + "new"}) {
		t.Errorf("withAppRefs: %v", got)
	}
}

func TestRolloutState(t *testing.T) {
	for _, c := range []struct {
		st   *swarmtypes.UpdateStatus
		done bool
		err  string
	}{
		{nil, false, ""},
		{&swarmtypes.UpdateStatus{State: swarmtypes.UpdateStateUpdating}, false, ""},
		{&swarmtypes.UpdateStatus{State: swarmtypes.UpdateStateRollbackStarted}, false, ""},
		{&swarmtypes.UpdateStatus{State: swarmtypes.UpdateStateCompleted}, true, ""},
		{&swarmtypes.UpdateStatus{State: swarmtypes.UpdateStateRollbackCompleted, Message: "task failed"}, true, "the new tasks did not become healthy; rolled back to the previous version, which keeps serving (task failed); see docker service ps --no-trunc"},
		{&swarmtypes.UpdateStatus{State: swarmtypes.UpdateStatePaused, Message: "m"}, true, "update paused: m; see docker service ps --no-trunc"},
		{&swarmtypes.UpdateStatus{State: swarmtypes.UpdateStateRollbackPaused, Message: "m"}, true, "update rollback_paused: m; see docker service ps --no-trunc"},
	} {
		done, err := rolloutState(c.st)
		if done != c.done || errString(err) != c.err {
			t.Errorf("rolloutState(%+v) = %v, %v", c.st, done, err)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestJobResult(t *testing.T) {
	withC := func(code int) *swarmtypes.ContainerStatus {
		return &swarmtypes.ContainerStatus{ContainerID: "c", ExitCode: code}
	}
	task := func(st swarmtypes.TaskState, cs *swarmtypes.ContainerStatus, errMsg, msg string) swarmtypes.Task {
		return swarmtypes.Task{Status: swarmtypes.TaskStatus{State: st, ContainerStatus: cs, Err: errMsg, Message: msg}}
	}
	for _, c := range []struct {
		t    swarmtypes.Task
		done bool
		exit int
		err  string
	}{
		{task(swarmtypes.TaskStateRunning, withC(0), "", ""), false, 0, ""},
		{task(swarmtypes.TaskStatePending, nil, "", ""), false, 0, ""},
		{task(swarmtypes.TaskStateComplete, withC(0), "", ""), true, 0, ""},
		{task(swarmtypes.TaskStateComplete, withC(4), "", ""), true, 4, ""},
		{task(swarmtypes.TaskStateComplete, &swarmtypes.ContainerStatus{}, "", "finished"), true, 0, "job task complete: finished"},
		{task(swarmtypes.TaskStateFailed, withC(2), "exit 2", ""), true, 2, ""},
		{task(swarmtypes.TaskStateFailed, withC(0), "oom", "x"), true, 0, "job task failed: oom"},
		{task(swarmtypes.TaskStateFailed, nil, "no container", ""), true, 0, "job task failed: no container"},
		{task(swarmtypes.TaskStateRejected, nil, "", "no suitable node"), true, 0, "job task rejected: no suitable node"},
		{task(swarmtypes.TaskStateShutdown, nil, "", ""), true, 0, "job task shutdown: "},
		{task(swarmtypes.TaskStateOrphaned, nil, "", ""), true, 0, "job task orphaned: "},
		{task(swarmtypes.TaskStateRemove, nil, "", ""), true, 0, "job task remove: "},
	} {
		done, exit, err := jobResult(c.t)
		if done != c.done || exit != c.exit || errString(err) != c.err {
			t.Errorf("jobResult(%+v) = %v, %d, %v", c.t.Status, done, exit, err)
		}
	}
}

var errBoom = errors.New("boom")
