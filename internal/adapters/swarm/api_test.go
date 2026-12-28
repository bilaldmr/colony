package swarm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	swarmtypes "github.com/moby/moby/api/types/swarm"

	"github.com/bilaldmr/colony/internal/codebase"
	"github.com/bilaldmr/colony/internal/kernel"
	"github.com/bilaldmr/colony/internal/secret"
	"github.com/bilaldmr/colony/runtimes/drupal"
)

func wantErr(t *testing.T, err error, sub string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), sub) {
		t.Fatalf("error = %v, want it to contain %q", err, sub)
	}
}

func TestNew(t *testing.T) {
	t.Setenv("DOCKER_API_VERSION", "")
	t.Setenv("DOCKER_CERT_PATH", "")
	t.Setenv("DOCKER_TLS_VERIFY", "")
	t.Setenv("DOCKER_HOST", "tcp://127.0.0.1:2375")
	o, err := New("/data", stackDB(kernel.DBPostgres), nil)
	if err != nil || o.db.Engine != kernel.DBPostgres || o.dataDir != "/data" || o.cli.DaemonHost() != "tcp://127.0.0.1:2375" || o.auth == nil {
		t.Fatalf("New = %+v, %v", o, err)
	}
	t.Setenv("DOCKER_HOST", "not a host")
	if _, err := New("/data", stackDB(kernel.DBMariaDB), nil); err == nil {
		t.Fatal("New with a bad DOCKER_HOST: no error")
	}
}

func TestEnsureSwarm(t *testing.T) {
	info := func(st swarmtypes.LocalNodeState, ctl bool) http.HandlerFunc {
		return jsonH(map[string]any{"Swarm": swarmtypes.Info{LocalNodeState: st, ControlAvailable: ctl}})
	}
	f, o := newFake(t)
	ctx := t.Context()

	f.on("GET /info", info(swarmtypes.LocalNodeStateActive, true))
	if err := o.EnsureSwarm(ctx); err != nil || len(f.find("POST /swarm/init")) != 0 {
		t.Fatalf("active manager: %v", err)
	}
	f.on("GET /info", info(swarmtypes.LocalNodeStateActive, false))
	wantErr(t, o.EnsureSwarm(ctx), "Swarm worker")
	f.on("GET /info", info(swarmtypes.LocalNodeStatePending, false))
	wantErr(t, o.EnsureSwarm(ctx), "swarm state is pending")
	f.on("GET /info", errH(http.StatusInternalServerError))
	wantErr(t, o.EnsureSwarm(ctx), "fake error")

	f.on("GET /info", info(swarmtypes.LocalNodeStateInactive, false))
	f.on("POST /swarm/init", jsonH("node1"))
	if err := o.EnsureSwarm(ctx); err != nil {
		t.Fatal(err)
	}
	var req swarmtypes.InitRequest
	f.last("POST /swarm/init", &req)
	if req.ListenAddr != "0.0.0.0:2377" {
		t.Errorf("init request: %+v", req)
	}
	f.on("POST /swarm/init", errH(http.StatusServiceUnavailable))
	wantErr(t, o.EnsureSwarm(ctx), "fake error")
}

func TestEnsureNetwork(t *testing.T) {
	f, o := newFake(t)
	ctx := t.Context()
	nets := []map[string]any{
		{"Name": "colony-edge-old", "Driver": "bridge"},
		{"Name": "colony-edge", "Driver": "overlay", "Attachable": true},
		{"Name": "colony-db", "Driver": "overlay"},
	}
	f.on("GET /networks", jsonH(nets))
	if err := o.EnsureNetwork(ctx, "colony-edge"); err != nil || len(f.find("POST /networks/create")) != 0 {
		t.Fatalf("existing network: %v", err)
	}
	if q := filtersOf(t, f.last("GET /networks", nil).Query); !q["name"]["colony-edge"] {
		t.Errorf("filters: %v", q)
	}
	wantErr(t, o.EnsureNetwork(ctx, "colony-db"), "not an attachable overlay")

	f.on("POST /networks/create", jsonH(map[string]string{"Id": "n1"}))
	if err := o.EnsureNetwork(ctx, "colony-new"); err != nil {
		t.Fatal(err)
	}
	var req map[string]any
	f.last("POST /networks/create", &req)
	if req["Name"] != "colony-new" || req["Driver"] != "overlay" || req["Attachable"] != true {
		t.Errorf("create request: %v", req)
	}

	f.on("GET /networks", errH(http.StatusInternalServerError))
	wantErr(t, o.EnsureNetwork(ctx, "colony-edge"), "fake error")
}

func TestSecrets(t *testing.T) {
	f, o := newFake(t)
	ctx := t.Context()
	f.on("GET /secrets", secretsH(t, sec("s1", "colony_db_root_old"), sec("s2", "colony_db_root")))

	ok, err := o.SecretExists(ctx, "colony_db_root")
	if !ok || err != nil {
		t.Fatalf("SecretExists = %v, %v", ok, err)
	}
	if ok, _ := o.SecretExists(ctx, "colony_db"); ok {
		t.Error("prefix match counted as existing")
	}
	r, err := o.secret(ctx, "colony_db_root")
	if err != nil || r != (Ref{ID: "s2", Name: "colony_db_root"}) {
		t.Errorf("secret = %+v, %v", r, err)
	}
	_, err = o.secret(ctx, "missing")
	wantErr(t, err, "secret missing does not exist")

	// EnsureSecret keeps an existing value and creates a missing one.
	if created, err := o.EnsureSecret(ctx, "colony_db_root", []byte("x")); created || err != nil {
		t.Errorf("EnsureSecret(existing) = %v, %v", created, err)
	}
	if len(f.find("POST /secrets/create")) != 0 {
		t.Error("existing secret recreated")
	}
	f.on("POST /secrets/create", jsonH(map[string]string{"ID": "new"}))
	if created, err := o.EnsureSecret(ctx, "colony_new", []byte("value")); !created || err != nil {
		t.Errorf("EnsureSecret(new) = %v, %v", created, err)
	}
	var spec swarmtypes.SecretSpec
	f.last("POST /secrets/create", &spec)
	if spec.Name != "colony_new" || string(spec.Data) != "value" {
		t.Errorf("create body: %+v", spec)
	}
	f.on("POST /secrets/create", errH(http.StatusConflict))
	if created, err := o.EnsureSecret(ctx, "colony_new", nil); created || err == nil {
		t.Errorf("EnsureSecret(create fails) = %v, %v", created, err)
	}

	// RemoveSecret removes by id and ignores a missing secret.
	f.on("DELETE /secrets/s2", jsonH(nil))
	if err := o.RemoveSecret(ctx, "colony_db_root"); err != nil {
		t.Fatal(err)
	}
	if err := o.RemoveSecret(ctx, "missing"); err != nil || len(f.find("DELETE /secrets/s2")) != 1 {
		t.Fatalf("RemoveSecret(missing) = %v", err)
	}
	f.on("DELETE /secrets/s2", errH(http.StatusInternalServerError))
	wantErr(t, o.RemoveSecret(ctx, "colony_db_root"), "fake error")

	f.on("GET /secrets", errH(http.StatusInternalServerError))
	if ok, err := o.SecretExists(ctx, "x"); ok || err == nil {
		t.Error("SecretExists: list error not returned")
	}
	if _, err := o.EnsureSecret(ctx, "x", nil); err == nil {
		t.Error("EnsureSecret: list error not returned")
	}
	if err := o.RemoveSecret(ctx, "x"); err == nil {
		t.Error("RemoveSecret: list error not returned")
	}
	if _, err := o.secret(ctx, "x"); err == nil || strings.Contains(err.Error(), "does not exist") {
		t.Errorf("secret: %v", err)
	}
}

func TestSettingsConfig(t *testing.T) {
	f, o := newFake(t)
	ctx := t.Context()
	name := settingsConfigName(drupal.SettingsPHP)
	cfgs := []swarmtypes.Config{{ID: "old", Spec: swarmtypes.ConfigSpec{Annotations: swarmtypes.Annotations{Name: name + "x"}}}}
	f.on("GET /configs", jsonH(cfgs))
	f.on("POST /configs/create", jsonH(map[string]string{"ID": "c1"}))
	r, err := o.settingsConfig(ctx, drupalRT)
	if err != nil || r != (Ref{ID: "c1", Name: name}) {
		t.Fatalf("settingsConfig(create) = %+v, %v", r, err)
	}
	var spec swarmtypes.ConfigSpec
	f.last("POST /configs/create", &spec)
	if spec.Name != name || !bytes.Equal(spec.Data, drupal.SettingsPHP) {
		t.Errorf("config body: %s", spec.Name)
	}
	if q := filtersOf(t, f.last("GET /configs", nil).Query); !q["name"][name] {
		t.Errorf("filters: %v", q)
	}

	f.on("GET /configs", jsonH(append(cfgs, swarmtypes.Config{ID: "cur", Spec: swarmtypes.ConfigSpec{Annotations: swarmtypes.Annotations{Name: name}}})))
	if r, err := o.settingsConfig(ctx, drupalRT); err != nil || r.ID != "cur" || len(f.find("POST /configs/create")) != 1 {
		t.Fatalf("settingsConfig(existing) = %+v, %v", r, err)
	}
	f.on("GET /configs", errH(http.StatusInternalServerError))
	if _, err := o.settingsConfig(ctx, drupalRT); err == nil {
		t.Fatal("list error not returned")
	}
}

func TestAppSecrets(t *testing.T) {
	f, o := newFake(t)
	ctx := t.Context()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	items := []swarmtypes.Secret{
		appSec("a1", "shop", "", "KEY", t0),
		appSec("a2", "shop", "", "KEY", t0.Add(time.Hour)), // newer KEY
		appSec("a3", "shop", "s1", "API", t0),
		appSec("b1", "blog", "", "KEY", t0),
		sec("r", "colony_registry_ro"),
	}
	f.on("GET /secrets", secretsH(t, items...))

	f.on("POST /secrets/create", jsonH(map[string]string{"ID": "n"}))
	if err := o.CreateAppSecret(ctx, secret.Secret{Codebase: "shop", Site: "s1", Name: "API"}, []byte("v")); err != nil {
		t.Fatal(err)
	}
	var spec swarmtypes.SecretSpec
	f.last("POST /secrets/create", &spec)
	if !strings.HasPrefix(spec.Name, appPrefix) || len(spec.Name) != len(appPrefix)+20 || string(spec.Data) != "v" ||
		spec.Labels[labelKind] != kindApp || spec.Labels[labelCodebase] != "shop" || spec.Labels[labelSite] != "s1" || spec.Labels[labelSecret] != "API" {
		t.Errorf("create body: %+v", spec)
	}

	list, err := o.ListAppSecrets(ctx, "shop")
	if err != nil || len(list) != 3 || list[1] != (secret.Secret{ID: "a2", Codebase: "shop", Name: "KEY", CreatedAt: t0.Add(time.Hour)}) {
		t.Fatalf("ListAppSecrets(shop) = %+v, %v", list, err)
	}
	if list, _ := o.ListAppSecrets(ctx, ""); len(list) != 4 {
		t.Errorf("ListAppSecrets(all) = %d", len(list))
	}

	refs, err := o.appRefs(ctx, "shop")
	if err != nil || len(refs) != 2 {
		t.Fatalf("appRefs = %v, %v", refs, err)
	}
	if refs[0].SecretID != "a2" || refs[0].SecretName != appPrefix+"a2" || refs[0].File.Name != "colony_app._.KEY" ||
		refs[1].SecretID != "a3" || refs[1].File.Name != "colony_app.s1.API" ||
		refs[0].File.UID != "33" || refs[0].File.GID != "33" || refs[0].File.Mode != 0o400 {
		t.Errorf("appRefs: %+v %+v", refs[0], refs[1])
	}
	// Skipping the newest version mounts the previous one; skipping all drops it.
	if refs, _ = o.appRefs(ctx, "shop", "a2"); refs[0].SecretID != "a1" {
		t.Errorf("appRefs(skip a2): %+v", refs[0])
	}
	if refs, _ = o.appRefs(ctx, "shop", "a1", "a2"); len(refs) != 1 || refs[0].SecretID != "a3" {
		t.Errorf("appRefs(skip a1 a2): %+v", refs)
	}

	f.on("DELETE /secrets/a1", jsonH(nil))
	if err := o.RemoveAppSecret(ctx, "a1"); err != nil {
		t.Fatal(err)
	}
	if err := o.RemoveAppSecret(ctx, "gone"); err != nil { // 404
		t.Fatalf("RemoveAppSecret(missing) = %v", err)
	}
	f.on("DELETE /secrets/a1", errH(http.StatusInternalServerError))
	wantErr(t, o.RemoveAppSecret(ctx, "a1"), "fake error")

	f.on("GET /secrets", errH(http.StatusInternalServerError))
	if _, err := o.ListAppSecrets(ctx, "shop"); err == nil {
		t.Error("ListAppSecrets: list error not returned")
	}
	if _, err := o.appRefs(ctx, "shop"); err == nil {
		t.Error("appRefs: list error not returned")
	}
}

func TestSyncAppSecrets(t *testing.T) {
	fastPolls(t, time.Second)
	f, o := newFake(t)
	ctx := t.Context()
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.on("GET /secrets", secretsH(t, appSec("a1", "shop", "", "KEY", t0)))
	refs := testRefs()
	refs.Apps[0].SecretName = appPrefix + "stale"
	web := service("w1", codebaseServiceSpec(codebase.Spec{Name: "shop", Image: "img:1"}, refs, myDB, nil, "/data"), 3)
	web.Spec.TaskTemplate.ForceUpdate = 2
	cron := service("c1", cronServiceSpec(codebase.Spec{Name: "shop", Image: "img:1"}, refs, myDB, nil, "/data"), 5)
	f.on("GET /services/colony-cb-shop", seq(jsonH(web), updating(swarmtypes.UpdateStateUpdating), updating(swarmtypes.UpdateStateCompleted)))
	f.on("GET /services/colony-cron-shop", jsonH(cron))
	f.on("POST /services/w1/update", jsonH(map[string]any{}))
	f.on("POST /services/c1/update", jsonH(map[string]any{}))

	if err := o.SyncAppSecrets(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		key, version string
		force        uint64
	}{{"POST /services/w1/update", "3", 3}, {"POST /services/c1/update", "5", 1}} {
		var spec swarmtypes.ServiceSpec
		got := f.last(c.key, &spec)
		if got.Query.Get("version") != c.version || spec.TaskTemplate.ForceUpdate != c.force {
			t.Errorf("%s: version %s force %d", c.key, got.Query.Get("version"), spec.TaskTemplate.ForceUpdate)
		}
		var names []string
		for _, s := range spec.TaskTemplate.ContainerSpec.Secrets {
			names = append(names, s.SecretName)
		}
		if strings.Join(names, ",") != "colony_registry_ro,colony_cb_shop_db,colony_cb_shop_salt,"+appPrefix+"a1" {
			t.Errorf("%s secrets: %v", c.key, names)
		}
		if spec.TaskTemplate.ContainerSpec.Image != "img:1" {
			t.Errorf("%s image changed: %s", c.key, spec.TaskTemplate.ContainerSpec.Image)
		}
	}
	if n := len(f.find("GET /services/colony-cb-shop")); n != 3 {
		t.Errorf("web inspected %d times, want 3 (sync + 2 rollout polls)", n)
	}

	// errors
	f.on("GET /services/colony-cb-shop", jsonH(web))
	f.on("POST /services/c1/update", errH(http.StatusInternalServerError))
	wantErr(t, o.SyncAppSecrets(ctx, "shop"), "fake error")
	f.on("GET /services/colony-cron-shop", errH(http.StatusNotFound))
	if err := o.SyncAppSecrets(ctx, "shop"); !cerrdefs.IsNotFound(err) {
		t.Errorf("missing cron service: %v", err)
	}
	f.on("GET /secrets", errH(http.StatusInternalServerError))
	wantErr(t, o.SyncAppSecrets(ctx, "shop"), "fake error")
}

func TestUpsertCodebaseCreate(t *testing.T) {
	fastPolls(t, time.Second)
	f, o := newFake(t)
	ctx := t.Context()
	f.on("GET /secrets", secretsH(t, sec("r", kernel.RegistryROSecret), sec("d", kernel.CodebaseDBSecret("shop")),
		sec("s", kernel.CodebaseSaltSecret("shop")), appSec("a1", "shop", "", "KEY", time.Now())))
	cfgName := settingsConfigName(drupal.SettingsPHP)
	f.on("GET /configs", jsonH([]swarmtypes.Config{{ID: "cfg", Spec: swarmtypes.ConfigSpec{Annotations: swarmtypes.Annotations{Name: cfgName}}}}))
	f.on("POST /services/create", jsonH(map[string]string{"ID": "new"}))
	status := func(running, desired uint64) http.HandlerFunc {
		return jsonH([]swarmtypes.Service{
			{Spec: swarmtypes.ServiceSpec{Annotations: swarmtypes.Annotations{Name: "colony-cb-shop-old"}}},
			{
				Spec:          swarmtypes.ServiceSpec{Annotations: swarmtypes.Annotations{Name: "colony-cb-shop"}},
				ServiceStatus: &swarmtypes.ServiceStatus{RunningTasks: running, DesiredTasks: desired},
			},
		})
	}
	f.on("GET /services", seq(jsonH([]swarmtypes.Service{}), status(0, 0), status(0, 1), status(1, 1)))

	if err := o.UpsertCodebase(ctx, codebase.Spec{Name: "shop", Image: "reg/shop:1"}); err != nil {
		t.Fatal(err)
	}
	creates := f.find("POST /services/create")
	if len(creates) != 2 {
		t.Fatalf("%d creates, want 2", len(creates))
	}
	if n := len(f.find("GET /services")); n != 4 {
		t.Errorf("service list polled %d times, want 4", n)
	}
	if q := f.last("GET /services", nil).Query; q.Get("status") != "true" || !filtersOf(t, q)["name"]["colony-cb-shop"] {
		t.Errorf("service list query: %v", q)
	}
	var web, cron swarmtypes.ServiceSpec
	if err := json.Unmarshal(creates[0].Body, &web); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(creates[1].Body, &cron); err != nil {
		t.Fatal(err)
	}
	if web.Name != "colony-cb-shop" || cron.Name != "colony-cron-shop" {
		t.Fatalf("created %s, %s", web.Name, cron.Name)
	}
	cs := web.TaskTemplate.ContainerSpec
	if cs.Image != "reg/shop:1" || cs.Mounts[0].Source != "/srv/colony/files/shop" || cs.Env[4] != "COLONY_DB_DRIVER=mysql" {
		t.Errorf("web spec: %s %+v %v", cs.Image, cs.Mounts, cs.Env)
	}
	var ids []string
	for _, s := range cs.Secrets {
		ids = append(ids, s.SecretID)
	}
	if strings.Join(ids, ",") != "r,d,s,a1" || cs.Configs[0].ConfigID != "cfg" || cs.Configs[0].ConfigName != cfgName {
		t.Errorf("web refs: %v %+v", ids, cs.Configs[0])
	}
	if cron.TaskTemplate.ContainerSpec.Command == nil {
		t.Error("cron has no command")
	}

	// The wait for the new service to run errors out or times out.
	f.on("GET /services", errH(http.StatusInternalServerError))
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop", Image: "i"}), "fake error")
	waitTimeout = 30 * time.Millisecond
	f.on("GET /services", status(0, 1))
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop", Image: "i"}), "waiting for colony-cb-shop to run")
}

func TestUpsertCodebaseUpdate(t *testing.T) {
	fastPolls(t, time.Second)
	f, o := newFake(t)
	ctx := t.Context()
	f.on("GET /secrets", secretsH(t, sec("r", kernel.RegistryROSecret), sec("d", kernel.CodebaseDBSecret("shop")), sec("s", kernel.CodebaseSaltSecret("shop"))))
	f.on("GET /configs", jsonH([]swarmtypes.Config{}))
	f.on("POST /configs/create", jsonH(map[string]string{"ID": "cfg"}))
	cur := service("w1", swarmtypes.ServiceSpec{}, 9)
	cur.Spec.TaskTemplate.ForceUpdate = 4
	f.on("GET /services/colony-cb-shop", seq(jsonH(cur), updating(swarmtypes.UpdateStateUpdating), updating(swarmtypes.UpdateStateCompleted)))
	f.on("GET /services/colony-cron-shop", jsonH(service("c1", swarmtypes.ServiceSpec{}, 2)))
	f.on("POST /services/w1/update", jsonH(map[string]any{}))
	f.on("POST /services/c1/update", jsonH(map[string]any{}))

	if err := o.UpsertCodebase(ctx, codebase.Spec{Name: "shop", Image: "reg/shop:2"}); err != nil {
		t.Fatal(err)
	}
	if len(f.find("POST /services/create")) != 0 || len(f.find("GET /services")) != 0 {
		t.Error("update path created or listed services")
	}
	var spec swarmtypes.ServiceSpec
	c := f.last("POST /services/w1/update", &spec)
	if c.Query.Get("version") != "9" || spec.TaskTemplate.ForceUpdate != 5 || spec.Name != "colony-cb-shop" || spec.TaskTemplate.ContainerSpec.Image != "reg/shop:2" {
		t.Errorf("web update: version %s force %d %s", c.Query.Get("version"), spec.TaskTemplate.ForceUpdate, spec.Name)
	}
	c = f.last("POST /services/c1/update", &spec)
	if c.Query.Get("version") != "2" || spec.TaskTemplate.ForceUpdate != 1 || spec.Name != "colony-cron-shop" {
		t.Errorf("cron update: version %s force %d %s", c.Query.Get("version"), spec.TaskTemplate.ForceUpdate, spec.Name)
	}

	// A rollback ends the wait with an error naming the service.
	f.on("GET /services/colony-cb-shop", seq(jsonH(cur), updating(swarmtypes.UpdateStateRollbackCompleted)))
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop", Image: "i"}), "colony-cb-shop: the new tasks did not become healthy; rolled back")
}

func TestUpsertCodebaseErrors(t *testing.T) {
	f, o := newFake(t)
	ctx := t.Context()
	all := []swarmtypes.Secret{sec("r", kernel.RegistryROSecret), sec("d", kernel.CodebaseDBSecret("shop")), sec("s", kernel.CodebaseSaltSecret("shop"))}
	for i, name := range []string{kernel.RegistryROSecret, kernel.CodebaseDBSecret("shop"), kernel.CodebaseSaltSecret("shop")} {
		f.on("GET /secrets", secretsH(t, all[:i]...))
		wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop"}), "secret "+name+" does not exist")
	}
	f.on("GET /secrets", secretsH(t, all...))
	f.on("GET /configs", errH(http.StatusInternalServerError))
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop"}), "fake error")

	f.on("GET /configs", jsonH([]swarmtypes.Config{{ID: "cfg", Spec: swarmtypes.ConfigSpec{Annotations: swarmtypes.Annotations{Name: settingsConfigName(drupal.SettingsPHP)}}}}))
	o.db.CAFile = filepath.Join(t.TempDir(), "missing.pem")
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop"}), "no such file")
	o.db.CAFile = ""
	f.on("GET /secrets", func(w http.ResponseWriter, r *http.Request) {
		if filtersOf(t, r.URL.Query())["label"] != nil {
			errH(http.StatusInternalServerError)(w, r)
			return
		}
		secretsH(t, all...)(w, r)
	})
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop"}), "fake error")

	f.on("GET /secrets", secretsH(t, all...))
	f.on("GET /services/colony-cb-shop", errH(http.StatusInternalServerError))
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop"}), "fake error")
	if len(f.find("POST /services/create")) != 0 {
		t.Error("created a service after an inspect error")
	}

	f.on("GET /services/colony-cb-shop", errH(http.StatusNotFound))
	f.on("POST /services/create", seq(jsonH(map[string]string{"ID": "w"}), errH(http.StatusConflict)))
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop", Image: "i"}), "fake error")
	f.on("POST /services/create", errH(http.StatusConflict))
	wantErr(t, o.UpsertCodebase(ctx, codebase.Spec{Name: "shop", Image: "i"}), "fake error")
	if n := len(f.find("POST /services/create")); n != 3 {
		t.Errorf("%d creates, want 3", n)
	}
}

func TestUpdateCronImageDotnet(t *testing.T) {
	f, o := newFake(t)
	spec := cronServiceSpec(codebase.Spec{Name: "net", Image: "a", Runtime: dotnetRT}, testRefs(), myDB, nil, "/data")
	spec.TaskTemplate.ContainerSpec.Configs = []*swarmtypes.ConfigReference{{ConfigID: "other", File: &swarmtypes.ConfigReferenceFileTarget{Name: "/etc/other"}}}
	f.on("GET /services/colony-cron-net", jsonH(service("c1", spec, 1)))
	f.on("POST /services/c1/update", jsonH(map[string]any{}))
	if err := o.UpdateCronImage(t.Context(), "net", "b"); err != nil {
		t.Fatal(err)
	}
	var got swarmtypes.ServiceSpec
	f.last("POST /services/c1/update", &got)
	if cs := got.TaskTemplate.ContainerSpec; len(cs.Configs) != 1 || cs.Configs[0].ConfigID != "other" || len(f.find("GET /configs")) != 0 {
		t.Errorf("configs: %+v", cs.Configs)
	}
}

func TestUpdateImage(t *testing.T) {
	fastPolls(t, time.Second)
	f, o := newFake(t)
	ctx := t.Context()
	cfgName := settingsConfigName(drupal.SettingsPHP)
	f.on("GET /configs", jsonH([]swarmtypes.Config{{ID: "cfg2", Spec: swarmtypes.ConfigSpec{Annotations: swarmtypes.Annotations{Name: cfgName}}}}))
	spec := codebaseServiceSpec(codebase.Spec{Name: "shop", Image: "reg/shop:1"}, testRefs(), myDB, nil, "/data")
	spec.TaskTemplate.ContainerSpec.Configs = append(spec.TaskTemplate.ContainerSpec.Configs,
		caRef(Ref{ID: "old-ca"}), // replaced by the current CA bundle
		&swarmtypes.ConfigReference{ConfigID: "other", File: &swarmtypes.ConfigReferenceFileTarget{Name: "/etc/other"}},
		&swarmtypes.ConfigReference{ConfigID: "runtime"})
	o.db.CAFile = filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(o.db.CAFile, []byte("new CA"), 0o644)
	f.on("POST /configs/create", jsonH(map[string]string{"ID": "new-ca"}))
	spec.TaskTemplate.ForceUpdate = 7
	web := service("w1", spec, 11)
	f.on("GET /services/colony-cb-shop", seq(jsonH(web), updating(swarmtypes.UpdateStateCompleted)))
	f.on("POST /services/w1/update", jsonH(map[string]any{}))

	if err := o.UpdateImage(ctx, "shop", "reg/shop:2"); err != nil {
		t.Fatal(err)
	}
	var got swarmtypes.ServiceSpec
	c := f.last("POST /services/w1/update", &got)
	cs := got.TaskTemplate.ContainerSpec
	if c.Query.Get("version") != "11" || got.TaskTemplate.ForceUpdate != 8 || cs.Image != "reg/shop:2" {
		t.Errorf("update: version %s force %d image %s", c.Query.Get("version"), got.TaskTemplate.ForceUpdate, cs.Image)
	}
	var ids []string
	for _, r := range cs.Configs {
		ids = append(ids, r.ConfigID)
	}
	if strings.Join(ids, ",") != "cfg2,new-ca,other,runtime" || cs.Configs[0].File.Name != drupalRT.DropIn || cs.Configs[0].ConfigName != cfgName {
		t.Errorf("configs: %v", ids)
	}
	if len(cs.Secrets) != 4 || cs.Env[0] != "COLONY_CODEBASE=shop" {
		t.Error("update lost the rest of the spec")
	}

	// errors
	f.on("GET /services/colony-cb-shop", seq(jsonH(web), errH(http.StatusInternalServerError)))
	wantErr(t, o.UpdateImage(ctx, "shop", "i"), "colony-cb-shop: Error response from daemon: fake error")
	f.on("POST /services/w1/update", errH(http.StatusInternalServerError))
	f.on("GET /services/colony-cb-shop", jsonH(web))
	wantErr(t, o.UpdateImage(ctx, "shop", "i"), "fake error")
	f.on("GET /services/colony-cb-shop", errH(http.StatusNotFound))
	if err := o.UpdateImage(ctx, "shop", "i"); !cerrdefs.IsNotFound(err) {
		t.Errorf("missing service: %v", err)
	}
	f.on("GET /services/colony-cb-shop", jsonH(web))
	f.on("GET /configs", errH(http.StatusInternalServerError))
	wantErr(t, o.UpdateImage(ctx, "shop", "i"), "fake error")
	f.on("GET /configs", jsonH([]swarmtypes.Config{{ID: "cfg2", Spec: swarmtypes.ConfigSpec{Annotations: swarmtypes.Annotations{Name: cfgName}}}}))
	os.Remove(o.db.CAFile)
	wantErr(t, o.UpdateImage(ctx, "shop", "i"), "no such file")
}

func TestUpdateCronImage(t *testing.T) {
	f, o := newFake(t)
	f.on("GET /configs", jsonH([]swarmtypes.Config{{ID: "cfg", Spec: swarmtypes.ConfigSpec{Annotations: swarmtypes.Annotations{Name: settingsConfigName(drupal.SettingsPHP)}}}}))
	f.on("GET /services/colony-cron-shop", jsonH(service("c1", cronServiceSpec(codebase.Spec{Name: "shop", Image: "a"}, testRefs(), myDB, nil, "/data"), 1)))
	f.on("POST /services/c1/update", jsonH(map[string]any{}))
	if err := o.UpdateCronImage(t.Context(), "shop", "reg/b:2"); err != nil {
		t.Fatal(err)
	}
	var got swarmtypes.ServiceSpec
	f.last("POST /services/c1/update", &got)
	if got.TaskTemplate.ContainerSpec.Image != "reg/b:2" || got.TaskTemplate.ForceUpdate != 1 {
		t.Errorf("cron update: %+v", got.TaskTemplate)
	}
	if len(f.find("GET /services/colony-cron-shop")) != 1 {
		t.Error("UpdateCronImage waited for a rollout")
	}
}

func TestRemoveCodebase(t *testing.T) {
	f, o := newFake(t)
	ctx := t.Context()
	t0 := time.Now()
	f.on("GET /secrets", secretsH(t, appSec("a1", "shop", "", "K", t0), appSec("a2", "shop", "s", "K", t0), appSec("b1", "blog", "", "K", t0)))
	f.on("DELETE /services/colony-cron-shop", jsonH(nil))
	// colony-cb-shop is already gone: a 404
	f.on("DELETE /secrets/a1", jsonH(nil))
	f.on("DELETE /secrets/a2", jsonH(nil))
	if err := o.RemoveCodebase(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if len(f.find("DELETE /services/colony-cron-shop")) != 1 || len(f.find("DELETE /services/colony-cb-shop")) != 1 ||
		len(f.find("DELETE /secrets/a1")) != 1 || len(f.find("DELETE /secrets/a2")) != 1 || len(f.find("DELETE /secrets/b1")) != 0 {
		t.Errorf("calls: %+v", f.calls)
	}

	f.on("DELETE /secrets/a2", errH(http.StatusInternalServerError))
	wantErr(t, o.RemoveCodebase(ctx, "shop"), "fake error")
	f.on("GET /secrets", errH(http.StatusInternalServerError))
	wantErr(t, o.RemoveCodebase(ctx, "shop"), "fake error")
	f.on("DELETE /services/colony-cron-shop", errH(http.StatusInternalServerError))
	wantErr(t, o.RemoveCodebase(ctx, "shop"), "fake error")
	if len(f.find("DELETE /services/colony-cb-shop")) != 3 {
		t.Error("web service removed after the cron removal failed")
	}
}

func TestPollCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	n := 0
	err := poll(ctx, "thing", func() (bool, error) { n++; return false, nil })
	if n != 1 || !strings.Contains(errString(err), "waiting for thing") || !strings.Contains(errString(err), context.Canceled.Error()) {
		t.Errorf("poll = %v after %d calls", err, n)
	}
	if err := poll(t.Context(), "x", func() (bool, error) { return false, errBoom }); !errors.Is(err, errBoom) {
		t.Errorf("poll error = %v", err)
	}
}

func TestWaitJob(t *testing.T) {
	fastPolls(t, 20*time.Millisecond)
	ctx := t.Context()
	tasks := func(sts ...swarmtypes.TaskState) []swarmtypes.Task {
		out := make([]swarmtypes.Task, len(sts))
		for i, st := range sts {
			out[i].Status.State = st
		}
		return out
	}

	// A running job may outlive waitTimeout.
	n := 0
	exit, err := waitJob(ctx, func() ([]swarmtypes.Task, error) {
		n++
		if n < 50 {
			return tasks(swarmtypes.TaskStateRunning), nil
		}
		done := tasks(swarmtypes.TaskStateComplete)
		done[0].Status.ContainerStatus = &swarmtypes.ContainerStatus{ContainerID: "c", ExitCode: 7}
		return done, nil
	})
	if exit != 7 || err != nil || n != 50 {
		t.Errorf("waitJob = %d, %v after %d polls", exit, err, n)
	}

	_, err = waitJob(ctx, func() ([]swarmtypes.Task, error) { return tasks(swarmtypes.TaskStatePending), nil })
	wantErr(t, err, "job did not start within 20ms")

	_, err = waitJob(ctx, func() ([]swarmtypes.Task, error) { return tasks(swarmtypes.TaskStateRejected), nil })
	wantErr(t, err, "job task rejected")

	if _, err = waitJob(ctx, func() ([]swarmtypes.Task, error) { return nil, errBoom }); !errors.Is(err, errBoom) {
		t.Errorf("tasks error = %v", err)
	}

	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = waitJob(cctx, func() ([]swarmtypes.Task, error) { return tasks(swarmtypes.TaskStateRunning), nil }); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled = %v", err)
	}
}

func completeTask(code int) []swarmtypes.Task {
	return []swarmtypes.Task{{Status: swarmtypes.TaskStatus{
		State:           swarmtypes.TaskStateComplete,
		ContainerStatus: &swarmtypes.ContainerStatus{ContainerID: "c", ExitCode: code},
	}}}
}

func TestDBJob(t *testing.T) {
	fastPolls(t, time.Second)
	f, o := newFake(t)
	ctx := t.Context()
	f.on("GET /secrets", secretsH(t, sec("root", kernel.DBRootSecret)))
	f.on("POST /services/create", jsonH(map[string]string{"ID": "job1"}))
	f.on("GET /services/job1/logs", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(append(logFrame(1, "out\n"), logFrame(2, "err\n")...))
	})
	running := []swarmtypes.Task{{Status: swarmtypes.TaskStatus{State: swarmtypes.TaskStateRunning}}}
	f.on("GET /tasks", seq(jsonH([]swarmtypes.Task{}), jsonH(running), jsonH(completeTask(3))))
	f.on("DELETE /services/job1", jsonH(nil))

	var out bytes.Buffer
	exit, err := o.DBJob(ctx, []string{"mysqldump", "--all"}, &out)
	if exit != 3 || err != nil {
		t.Fatalf("DBJob = %d, %v", exit, err)
	}
	if out.String() != "out\nerr\n" {
		t.Errorf("output %q", out.String())
	}
	var spec swarmtypes.ServiceSpec
	f.last("POST /services/create", &spec)
	checkJob(t, spec)
	cs := spec.TaskTemplate.ContainerSpec
	if cs.Image != "mariadb:11.8.10" || strings.Join(cs.Command, " ") != "mysqldump --all" || len(cs.Configs) != 0 || cs.Secrets[0].SecretID != "root" || cs.Mounts[0].Source != "/srv/colony/backups" {
		t.Errorf("job spec: %+v", cs)
	}
	lq := f.last("GET /services/job1/logs", nil).Query
	if lq.Get("follow") != "1" || lq.Get("stdout") != "1" || lq.Get("stderr") != "1" {
		t.Errorf("logs query: %v", lq)
	}
	if tq := filtersOf(t, f.last("GET /tasks", nil).Query); !tq["service"]["job1"] {
		t.Errorf("tasks filter: %v", tq)
	}
	if len(f.find("DELETE /services/job1")) != 1 {
		t.Error("job service not removed")
	}

	// A managed database: its client image, address and CA bundle (a config named after its content).
	ca := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(ca, []byte("PEM"), 0o644)
	o.db = kernel.Database{Engine: kernel.DBPostgres, Host: "pg.example.com", Port: 5432, User: "adm", CAFile: ca, Image: "postgres:17"}
	f.on("GET /configs", jsonH([]swarmtypes.Config{}))
	f.on("POST /configs/create", jsonH(map[string]string{"ID": "ca1"}))
	f.on("GET /tasks", jsonH(completeTask(0)))
	if _, err := o.DBJob(ctx, []string{"pg_dump"}, &out); err != nil {
		t.Fatal(err)
	}
	var cfg swarmtypes.ConfigSpec
	f.last("POST /configs/create", &cfg)
	if cfg.Name != configName("colony_db_ca_", []byte("PEM")) || string(cfg.Data) != "PEM" {
		t.Errorf("CA config %s %q", cfg.Name, cfg.Data)
	}
	f.last("POST /services/create", &spec)
	cs = spec.TaskTemplate.ContainerSpec
	if cs.Image != "postgres:17" || len(cs.Configs) != 1 || cs.Configs[0].ConfigID != "ca1" || cs.Configs[0].File.Name != kernel.CATarget ||
		!slices.Contains(cs.Env, "COLONY_DB_USER=adm") || !slices.Contains(cs.Env, "PGSSLMODE=verify-full") {
		t.Errorf("managed job spec: %+v", cs)
	}

	// errors
	os.Remove(ca)
	_, err = o.DBJob(ctx, nil, &out)
	wantErr(t, err, "no such file")
	f.on("GET /secrets", secretsH(t))
	_, err = o.DBJob(ctx, nil, &out)
	wantErr(t, err, "secret colony_db_root does not exist")
}

// With token sign-in, each DB job gets a fresh token secret, mounted where
// colony_db_root would be; earlier jobs' token secrets are removed.
func TestDBJobToken(t *testing.T) {
	fastPolls(t, time.Second)
	f, o := newFake(t)
	ctx := t.Context()
	o.db = kernel.Database{Engine: kernel.DBPostgres, Host: "pg.example.com", Port: 5432, User: "adm", Image: "postgres:18.7-alpine"}
	o.dbPassword = func(context.Context) (string, error) { return "tok-1", nil }
	old := sec("old1", tokenPrefix+"aaaa")
	old.Spec.Labels = map[string]string{labelKind: kindToken}
	f.on("GET /secrets", secretsH(t, old, sec("root", kernel.DBRootSecret)))
	f.on("DELETE /secrets/old1", errH(http.StatusConflict)) // still in use: left for next time
	f.on("POST /secrets/create", jsonH(map[string]string{"ID": "tok1"}))
	f.on("POST /services/create", jsonH(map[string]string{"ID": "job1"}))
	f.on("GET /services/job1/logs", jsonH(nil))
	f.on("GET /tasks", jsonH(completeTask(0)))
	f.on("DELETE /services/job1", jsonH(nil))
	if _, err := o.DBJob(ctx, []string{"pg_dump"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if len(f.find("DELETE /secrets/old1")) != 1 {
		t.Error("old token secret not removed")
	}
	var ss swarmtypes.SecretSpec
	f.last("POST /secrets/create", &ss)
	if !strings.HasPrefix(ss.Name, tokenPrefix) || ss.Labels[labelKind] != kindToken || string(ss.Data) != "tok-1" {
		t.Errorf("token secret %+v", ss)
	}
	var spec swarmtypes.ServiceSpec
	f.last("POST /services/create", &spec)
	if s := spec.TaskTemplate.ContainerSpec.Secrets; len(s) != 1 || s[0].SecretID != "tok1" || s[0].SecretName != ss.Name || s[0].File.Name != kernel.DBRootSecret {
		t.Errorf("job secrets %+v", s[0])
	}

	f.on("POST /secrets/create", errH(http.StatusInternalServerError))
	_, err := o.DBJob(ctx, nil, io.Discard)
	wantErr(t, err, "")
	o.dbPassword = func(context.Context) (string, error) { return "", errors.New("no role") }
	_, err = o.DBJob(ctx, nil, io.Discard)
	wantErr(t, err, "no role")
	f.on("GET /secrets", errH(http.StatusInternalServerError))
	_, err = o.DBJob(ctx, nil, io.Discard)
	wantErr(t, err, "")
}

func TestDrush(t *testing.T) {
	fastPolls(t, time.Second)
	f, o := newFake(t)
	ctx := t.Context()
	web := codebaseServiceSpec(codebase.Spec{Name: "shop", Image: "reg/shop:1"}, testRefs(), myDB, nil, "/data")
	f.on("GET /services/colony-cb-shop", jsonH(service("w1", web, 1)))
	f.on("POST /services/create", jsonH(map[string]string{"ID": "job2"}))
	// The log stream fails; the exit code is still reported.
	f.on("GET /services/job2/logs", errH(http.StatusInternalServerError))
	f.on("GET /tasks", jsonH(completeTask(0)))
	f.on("DELETE /services/job2", jsonH(nil))

	var out bytes.Buffer
	exit, err := o.Run(ctx, "shop", []string{"drush", "--uri=https://a.example", "cr"}, &out)
	if exit != 0 || err != nil {
		t.Fatalf("Drush = %d, %v", exit, err)
	}
	var spec swarmtypes.ServiceSpec
	f.last("POST /services/create", &spec)
	checkJob(t, spec)
	if strings.Join(spec.TaskTemplate.ContainerSpec.Command, " ") != "drush --uri=https://a.example cr" || spec.TaskTemplate.ContainerSpec.Image != "reg/shop:1" {
		t.Errorf("job spec: %+v", spec.TaskTemplate.ContainerSpec)
	}

	// A failing task list ends the job (and the followed log stream) with the error.
	logsCancelled := make(chan struct{})
	f.on("GET /services/job2/logs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(logFrame(1, "started\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(logsCancelled)
	})
	f.on("GET /tasks", errH(http.StatusInternalServerError))
	out.Reset()
	_, err = o.Run(ctx, "shop", []string{"drush"}, &out)
	wantErr(t, err, "fake error")
	select {
	case <-logsCancelled:
	case <-time.After(5 * time.Second):
		t.Error("log stream not cancelled")
	}
	if len(f.find("DELETE /services/job2")) != 2 {
		t.Error("job service not removed after an error")
	}

	f.on("POST /services/create", errH(http.StatusInternalServerError))
	_, err = o.Run(ctx, "shop", []string{"drush"}, &out)
	wantErr(t, err, "fake error")

	f.on("GET /services/colony-cb-shop", errH(http.StatusNotFound))
	_, err = o.Run(ctx, "shop", []string{"drush"}, &out)
	wantErr(t, err, "codebase shop")
	if !cerrdefs.IsNotFound(err) {
		t.Errorf("not found lost in wrap: %v", err)
	}
}

func TestRegistryAuth(t *testing.T) {
	f, o := newFake(t)
	f.on("POST /services/create", jsonH(map[string]string{"ID": "new"}))
	f.on("POST /services/w1/update", jsonH(map[string]any{}))
	spec := swarmtypes.ServiceSpec{TaskTemplate: swarmtypes.TaskSpec{ContainerSpec: &swarmtypes.ContainerSpec{Image: "123.dkr.ecr.eu-west-1.amazonaws.com/site:3"}}}
	ctx := t.Context()
	if _, err := o.create(ctx, spec, false); err != nil {
		t.Fatal(err)
	}
	if err := o.update(ctx, swarmtypes.Service{ID: "w1"}, spec, false); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"POST /services/create", "POST /services/w1/update"} {
		if c := f.last(k, nil); c.Auth != "auth:123.dkr.ecr.eu-west-1.amazonaws.com/site:3" {
			t.Errorf("%s: X-Registry-Auth %q", k, c.Auth)
		}
	}

	// No credentials, nothing sent; a credential error stops the call.
	o.auth = func(context.Context, string) (string, error) { return "", nil }
	if _, err := o.create(ctx, spec, false); err != nil || f.last("POST /services/create", nil).Auth != "" {
		t.Errorf("anonymous: %v", err)
	}
	n := len(f.calls)
	boom := errors.New("no instance role")
	o.auth = func(context.Context, string) (string, error) { return "", boom }
	if _, err := o.create(ctx, spec, false); !errors.Is(err, boom) {
		t.Errorf("create: %v", err)
	}
	if err := o.update(ctx, swarmtypes.Service{ID: "w1"}, spec, false); !errors.Is(err, boom) {
		t.Errorf("update: %v", err)
	}
	if len(f.calls) != n {
		t.Error("the API was called despite the credential error")
	}
}

// A job's log stream that stays open after the job is cut after logTail.
func TestJobLogsStayOpen(t *testing.T) {
	fastPolls(t, time.Second)
	old := logTail
	logTail = 100 * time.Millisecond
	t.Cleanup(func() { logTail = old })
	f, o := newFake(t)
	f.on("GET /secrets", secretsH(t, sec("root", kernel.DBRootSecret)))
	f.on("POST /services/create", jsonH(map[string]string{"ID": "job1"}))
	f.on("GET /services/job1/logs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(logFrame(1, "out\n"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	f.on("GET /tasks", jsonH(completeTask(0)))
	f.on("DELETE /services/job1", jsonH(nil))
	var out bytes.Buffer
	if exit, err := o.DBJob(t.Context(), []string{"true"}, &out); exit != 0 || err != nil || out.String() != "out\n" {
		t.Errorf("DBJob = %d, %v, %q", exit, err, out.String())
	}
}
