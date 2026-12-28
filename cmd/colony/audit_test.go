package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func redirectAudit(t *testing.T) string {
	t.Helper()
	old := auditPath
	auditPath = filepath.Join(t.TempDir(), "log", "audit.log")
	t.Cleanup(func() { auditPath = old })
	return auditPath
}

func TestAuditAppendsJSONLines(t *testing.T) {
	path := redirectAudit(t)
	for _, e := range []auditEntry{
		{Time: time.Unix(1, 0).UTC(), User: "a", UID: 1000, Via: "local", Args: []string{"site", "list"}, Exit: 0, Duration: "1ms"},
		{Time: time.Unix(2, 0).UTC(), User: "b", UID: 1001, Via: "agent", Role: "viewer", Args: []string{"drush"}, Exit: 77, Denied: true, Duration: "2ms"},
	} {
		audit(e)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("lines = %q", lines)
	}
	var e auditEntry
	if err := json.Unmarshal([]byte(lines[1]), &e); err != nil {
		t.Fatal(err)
	}
	if e.User != "b" || !e.Denied || e.Exit != 77 || e.Role != "viewer" || e.Args[0] != "drush" {
		t.Errorf("entry = %+v", e)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, %v", fi.Mode(), err)
	}
	if !strings.Contains(lines[0], `"via":"local"`) || strings.Contains(lines[0], `"role"`) || strings.Contains(lines[0], `"denied"`) {
		t.Errorf("omitempty fields leaked: %s", lines[0])
	}
}

func TestAuditNeverFails(t *testing.T) {
	old := auditPath
	t.Cleanup(func() { auditPath = old })
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// directory cannot be created: a file is in the way
	auditPath = filepath.Join(file, "sub", "audit.log")
	audit(auditEntry{Via: "local"})
	// the log itself cannot be opened: a directory is in the way
	auditPath = dir
	audit(auditEntry{Via: "local"})
}
