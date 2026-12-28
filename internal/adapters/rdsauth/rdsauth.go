// Package rdsauth signs in to Amazon RDS with IAM: a token valid for 15
// minutes, signed with the host's AWS credentials (the instance role, or the
// usual environment and files), in place of a password. Nothing to store or
// rotate; a stolen token expires, and the role can be revoked in IAM.
package rdsauth

import (
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/rds/auth"

	"github.com/bilaldmr/colony/internal/kernel"
)

// Region is the AWS region of an RDS host name
// (<name>.<id>.<region>.rds.amazonaws.com), else AWS_REGION.
func Region(host string) (string, error) {
	if p := strings.Split(strings.TrimSuffix(host, ".cn"), "."); len(p) == 6 && p[3] == "rds" && p[4] == "amazonaws" {
		return p[2], nil
	}
	if r := os.Getenv("AWS_REGION"); r != "" {
		return r, nil
	}
	return "", errors.New("no AWS region for " + host + ": use the RDS endpoint name, or set AWS_REGION")
}

// Password returns a function that makes a fresh token for db's admin user,
// for each new connection.
func Password(db kernel.Database) (func(context.Context) (string, error), error) {
	region, err := Region(db.Host)
	if err != nil {
		return nil, err
	}
	endpoint := net.JoinHostPort(db.Host, strconv.Itoa(db.Port))
	return func(ctx context.Context) (string, error) {
		cfg, err := config.LoadDefaultConfig(ctx, config.WithRegion(region))
		if err == nil {
			var tok string
			if tok, err = auth.BuildAuthToken(ctx, endpoint, region, db.User, cfg.Credentials); err == nil {
				return tok, nil
			}
		}
		return "", errors.New("RDS IAM token for " + db.User + "@" + db.Host + ": " + err.Error())
	}, nil
}
