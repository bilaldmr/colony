// Package s3store keeps backup archives in an S3-compatible bucket (AWS S3,
// Cloudflare R2, Hetzner Object Storage, ...), off the host. An archive
// streams up as it is written and appears in the bucket only when complete.
//
// The credentials need only s3:PutObject and s3:GetObject on the bucket: with
// no delete right, and versioning or object lock on the bucket, someone who
// takes the host cannot destroy the backups.
package s3store

import (
	"context"
	"errors"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/bilaldmr/colony/internal/kernel"
)

// ponytail: 64 MiB parts buffer 64 MiB per upload and cap an archive at
// 640 GiB (10,000 parts); raise partSize for larger sites.
const partSize = 64 << 20

// Store is a bucket and a key prefix.
type Store struct {
	cli            *minio.Client
	bucket, prefix string
}

// New connects to cfg's bucket. Credentials come from credsFile (AWS
// credentials format, profile "default"), else AWS_ACCESS_KEY_ID and
// AWS_SECRET_ACCESS_KEY, else the instance's role.
func New(cfg kernel.BackupS3, credsFile string) (*Store, error) {
	u, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, errors.New("backup_s3 endpoint: " + err.Error())
	}
	if u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || strings.Trim(u.Path, "/") != "" {
		return nil, errors.New("backup_s3 endpoint " + strconv.Quote(cfg.Endpoint) + " must be http(s)://host[:port]")
	}
	if cfg.Bucket == "" {
		return nil, errors.New("backup_s3 bucket is required")
	}
	creds := credentials.NewChainCredentials([]credentials.Provider{
		&credentials.FileAWSCredentials{Filename: credsFile, Profile: "default"},
		&credentials.EnvAWS{},
		&credentials.IAM{},
	})
	cli, err := minio.New(u.Host, &minio.Options{Creds: creds, Secure: u.Scheme == "https", Region: cfg.Region})
	if err != nil {
		return nil, err
	}
	return &Store{cli: cli, bucket: cfg.Bucket, prefix: strings.Trim(cfg.Prefix, "/")}, nil
}

func (s *Store) ref(key string) string { return "s3://" + s.bucket + "/" + key }

// NewArchive starts <prefix>/<site>/<stamp>.tar.gz<ext>; a taken name gets
// -1, -2... Commit finishes the upload; Discard aborts it.
func (s *Store) NewArchive(site, stamp, ext string) (kernel.ArchiveWriter, error) {
	ctx := context.Background()
	base := path.Join(s.prefix, site, stamp)
	key := ""
	for i := 0; key == ""; i++ {
		k := base + ".tar.gz" + ext
		if i > 0 {
			k = base + "-" + strconv.Itoa(i) + ".tar.gz" + ext
		}
		// ponytail: check-then-put; two backups of one site in the same
		// second from two hosts could collide. One host takes them in turn.
		_, err := s.cli.StatObject(ctx, s.bucket, k, minio.StatObjectOptions{})
		switch {
		case minio.ToErrorResponse(err).Code == minio.NoSuchKey:
			key = k
		case err != nil:
			return nil, errors.New("backup bucket " + s.bucket + ": " + err.Error())
		}
	}
	pr, pw := io.Pipe()
	a := &archive{pw: pw, ref: s.ref(key), done: make(chan error, 1)}
	go func() {
		_, err := s.cli.PutObject(ctx, s.bucket, key, pr, -1,
			minio.PutObjectOptions{PartSize: partSize, ContentType: "application/octet-stream"})
		pr.CloseWithError(err) // a failed upload stops the writer
		a.done <- err
	}()
	return a, nil
}

type archive struct {
	pw       *io.PipeWriter
	ref      string
	done     chan error
	finished bool
}

var errDiscarded = errors.New("archive discarded")

func (a *archive) Write(p []byte) (int, error) { return a.pw.Write(p) }

// Commit ends the stream and waits for the upload to complete.
func (a *archive) Commit() (string, error) {
	if a.finished {
		return "", errors.New("archive already committed or discarded")
	}
	a.finished = true
	_ = a.pw.Close() // never fails
	if err := <-a.done; err != nil {
		return "", errors.New("upload " + a.ref + ": " + err.Error())
	}
	return a.ref, nil
}

// Discard aborts the upload: nothing appears in the bucket. It reports an
// upload that had already failed for another reason.
func (a *archive) Discard() error {
	if a.finished {
		return nil
	}
	a.finished = true
	_ = a.pw.CloseWithError(errDiscarded) // never fails
	if err := <-a.done; err != nil && !errors.Is(err, errDiscarded) {
		return err
	}
	return nil
}

// OpenArchive reads an archive by its s3://<bucket>/<key> reference.
func (s *Store) OpenArchive(ref string) (io.ReadCloser, error) {
	key, ok := strings.CutPrefix(ref, "s3://"+s.bucket+"/")
	if !ok {
		return nil, errors.New("not in the backup bucket " + s.bucket)
	}
	obj, err := s.cli.GetObject(context.Background(), s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}
	if _, err := obj.Stat(); err != nil { // GetObject is lazy: report a missing archive now
		_ = obj.Close()
		return nil, err
	}
	return obj, nil
}
