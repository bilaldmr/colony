package rdsauth

import (
	"net/url"
	"strings"
	"testing"

	"github.com/bilaldmr/colony/internal/kernel"
)

const host = "colony.abc123.eu-central-1.rds.amazonaws.com"

func TestRegion(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	for h, want := range map[string]string{
		host: "eu-central-1",
		"colony.cluster-abc123.cn-north-1.rds.amazonaws.com.cn": "cn-north-1",
	} {
		if got, err := Region(h); err != nil || got != want {
			t.Errorf("Region(%s) = %q, %v", h, got, err)
		}
	}
	if _, err := Region("db.internal"); err == nil || !strings.Contains(err.Error(), "AWS_REGION") {
		t.Errorf("no region: %v", err)
	}
	t.Setenv("AWS_REGION", "us-east-2")
	if got, _ := Region("db.internal"); got != "us-east-2" {
		t.Errorf("from AWS_REGION: %q", got)
	}
}

func TestPassword(t *testing.T) {
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/none")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/none")
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	db := kernel.Database{Host: host, Port: 5432, User: "colony_admin"}
	pw, err := Password(db)
	if err != nil {
		t.Fatal(err)
	}
	tok, err := pw(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// host:port/?Action=connect&DBUser=...&X-Amz-...: a presigned rds-db request.
	u, err := url.Parse("https://" + tok)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != host+":5432" || q.Get("Action") != "connect" || q.Get("DBUser") != "colony_admin" ||
		!strings.Contains(q.Get("X-Amz-Credential"), "/eu-central-1/rds-db/aws4_request") || q.Get("X-Amz-Signature") == "" {
		t.Errorf("token %s", tok)
	}

	if _, err := Password(kernel.Database{Host: "db.internal"}); err == nil {
		t.Error("no region: want error")
	}

	// Without credentials (and no instance metadata to ask).
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	if _, err := pw(t.Context()); err == nil || !strings.HasPrefix(err.Error(), "RDS IAM token for colony_admin@"+host+": ") {
		t.Errorf("no credentials: %v", err)
	}
	// A broken AWS config file.
	t.Setenv("AWS_CONFIG_FILE", "/")
	if _, err := pw(t.Context()); err == nil {
		t.Error("broken config: want error")
	}
}
