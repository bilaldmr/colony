package kernel

import (
	"reflect"
	"strings"
	"testing"
)

func TestRuntimes(t *testing.T) {
	d, err := RuntimeNamed("")
	if err != nil || d.Name != RuntimeDrupal || !d.Supports(DBPostgres) {
		t.Fatalf("default: %+v %v", d, err)
	}
	w, _ := RuntimeNamed(RuntimeWordPress)
	if w.Supports(DBPostgres) || !w.Supports(DBMariaDB) || !w.InDocroot || !d.InDocroot {
		t.Errorf("wordpress: %+v", w)
	}
	if _, err := RuntimeNamed("rails"); err == nil || !strings.Contains(err.Error(), `"rails"`) {
		t.Errorf("unknown: %v", err)
	}
	for _, tc := range []struct {
		got, want []string
	}{
		{d.Command("https://a", []string{"st"}), []string{"drush", "--uri=https://a", "st"}},
		{w.Command("https://a", []string{"cli", "info"}), []string{"wp", "--url=https://a", "cli", "info"}},
		{d.Install("blog", "blog.ex", "pw", "", true), []string{"site:install", "standard", "--site-name=blog", "--account-name=admin", "--account-pass=pw", "-y", "--existing-config"}},
		{d.Install("blog", "blog.ex", "pw", "minimal", false), []string{"site:install", "minimal", "--site-name=blog", "--account-name=admin", "--account-pass=pw", "-y"}},
		{w.Install("blog", "blog.ex", "pw", "x", true), []string{"core", "install", "--url=https://blog.ex", "--title=blog", "--admin_user=admin", "--admin_password=pw", "--admin_email=admin@blog.ex", "--skip-email"}},
		{d.Maintenance(true), []string{"state:set", "system.maintenance_mode", "1", "--input-format=integer"}},
		{d.Maintenance(false), []string{"state:set", "system.maintenance_mode", "0", "--input-format=integer"}},
		{w.Maintenance(true), nil},
		{d.CacheClear(), []string{"cache:rebuild"}},
		{w.CacheClear(), []string{"cache", "flush"}},
		{d.Cron(), []string{"cron"}},
		{w.Cron(), []string{"cron", "event", "run", "--due-now"}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("got %q want %q", tc.got, tc.want)
		}
	}
	n, _ := RuntimeNamed(RuntimeDotnet)
	if !reflect.DeepEqual(n.Install("blog", "b.ex", "pw", "", false), []string{"install", "--title=blog", "--admin-password=pw"}) ||
		!reflect.DeepEqual(n.Update(true), [][]string{{"migrate"}}) || n.Maintenance(true) != nil ||
		!reflect.DeepEqual(n.Hosts(), []string{"colony-app", "hosts"}) || n.Port != 8080 || n.DropIn != "" ||
		!reflect.DeepEqual(n.Command("https://a", []string{"cron"}), []string{"colony-app", "--url=https://a", "cron"}) ||
		!reflect.DeepEqual(d.Hosts(), []string{"php", d.DropIn, "hosts"}) {
		t.Errorf("dotnet: %+v", n)
	}
	if !reflect.DeepEqual(d.Update(false), [][]string{{"deploy", "-y"}}) ||
		!reflect.DeepEqual(d.Update(true), [][]string{{"updatedb", "-y"}, {"cache:rebuild"}}) ||
		!reflect.DeepEqual(w.Update(false), [][]string{{"core", "update-db"}, {"cache", "flush"}}) {
		t.Error("update steps")
	}
}
