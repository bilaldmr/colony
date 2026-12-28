// Package azstore keeps backup archives in an Azure Blob Storage container,
// off the host. An archive streams up as uncommitted blocks and appears only
// when Commit commits them; a discarded one never does (Azure drops
// uncommitted blocks after a week).
//
// Give the identity only "Storage Blob Data Contributor" on the container,
// and turn on soft delete or an immutability policy: whoever takes the host
// then cannot destroy the backups.
package azstore

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blob"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/bloberror"
	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob/blockblob"

	"github.com/bilaldmr/colony/internal/kernel"
)

// ponytail: 4 uploads of 16 MiB blocks buffer 64 MiB and cap an archive at
// about 780 GiB (50,000 blocks); raise blockSize for larger sites.
const (
	blockSize   = 16 << 20
	concurrency = 4
)

// Store is a container and a name prefix. It talks to blobs only: the
// SDK's container client would bring Apache Arrow along (blob queries).
type Store struct {
	url               *url.URL // the container's
	container, prefix string
	blob              func(url string) (*blockblob.Client, error)
}

// New connects to cfg's container. The account key comes from keyFile (the
// key alone), else AZURE_STORAGE_KEY; without a key, the VM's managed
// identity is used.
func New(cfg kernel.BackupAzure, keyFile string) (*Store, error) {
	if cfg.Account == "" || cfg.Container == "" {
		return nil, errors.New("backup_azure account and container are required")
	}
	endpoint := cfg.Endpoint
	if endpoint == "" {
		endpoint = "https://" + cfg.Account + ".blob.core.windows.net/"
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return nil, errors.New("backup_azure endpoint " + strconv.Quote(endpoint) + " must be http(s)://host[/account]")
	}
	if _, err := segments(cfg.Container); err != nil || strings.Contains(cfg.Container, "/") {
		return nil, errors.New("backup_azure container " + strconv.Quote(cfg.Container) + " is not a container name")
	}
	u = u.JoinPath(url.PathEscape(cfg.Container))
	key := os.Getenv("AZURE_STORAGE_KEY")
	if b, err := os.ReadFile(keyFile); err == nil {
		key = strings.TrimSpace(string(b))
	}
	s := &Store{url: u, container: cfg.Container, prefix: strings.Trim(cfg.Prefix, "/")}
	if key != "" {
		var cred *blob.SharedKeyCredential
		cred, err = blob.NewSharedKeyCredential(cfg.Account, key)
		s.blob = func(u string) (*blockblob.Client, error) {
			return blockblob.NewClientWithSharedKeyCredential(u, cred, nil)
		}
	} else {
		var cred *azidentity.ManagedIdentityCredential
		cred, err = azidentity.NewManagedIdentityCredential(nil)
		s.blob = func(u string) (*blockblob.Client, error) { return blockblob.NewClient(u, cred, nil) }
	}
	if err != nil {
		return nil, errors.New("backup_azure credentials: " + err.Error())
	}
	return s, nil
}

func (s *Store) ref(name string) string { return "azblob://" + s.container + "/" + name }

// NewArchive starts <prefix>/<site>/<stamp>.tar.gz<ext>; a taken name gets
// -1, -2... Commit finishes the upload; Discard abandons it.
func (s *Store) NewArchive(site, stamp, ext string) (kernel.ArchiveWriter, error) {
	ctx, cancel := context.WithCancel(context.Background())
	base := path.Join(s.prefix, site, stamp)
	var bb *blockblob.Client
	var name string
	for i := 0; bb == nil; i++ {
		name = base + ".tar.gz" + ext
		if i > 0 {
			name = base + "-" + strconv.Itoa(i) + ".tar.gz" + ext
		}
		// ponytail: check-then-put; two hosts backing up one site in the
		// same second could collide. One host takes them in turn.
		c, err := s.client(name)
		if err == nil {
			_, err = c.GetProperties(ctx, nil)
		}
		switch {
		case bloberror.HasCode(err, bloberror.BlobNotFound):
			bb = c
		case err != nil:
			cancel()
			return nil, errors.New("backup container " + s.container + ": " + short(err))
		}
	}
	pr, pw := io.Pipe()
	a := &archive{pw: pw, ref: s.ref(name), done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(a.done)
		_, a.err = bb.UploadStream(ctx, pr, &blockblob.UploadStreamOptions{BlockSize: blockSize, Concurrency: concurrency})
		pr.CloseWithError(a.err) // a failed upload stops the writer
	}()
	return a, nil
}

type archive struct {
	pw       *io.PipeWriter
	ref      string
	done     chan struct{} // closed when the upload returns
	err      error         // its error, set before done is closed
	cancel   context.CancelFunc
	finished bool
}

var errDiscarded = errors.New("archive discarded")

func (a *archive) Write(p []byte) (int, error) { return a.pw.Write(p) }

// Commit ends the stream and waits for the block list to be committed.
func (a *archive) Commit() (string, error) {
	if a.finished {
		return "", errors.New("archive already committed or discarded")
	}
	a.finished = true
	defer a.cancel()
	_ = a.pw.Close() // never fails
	<-a.done
	if a.err != nil {
		return "", errors.New("upload " + a.ref + ": " + short(a.err))
	}
	return a.ref, nil
}

// Discard abandons the upload: no block list is committed, nothing appears,
// whatever error the upload ended with. (The SDK reads a stream to its end
// even after a block failed, so an earlier failure cannot be told apart.)
func (a *archive) Discard() error {
	if a.finished {
		return nil
	}
	a.finished = true
	defer a.cancel()
	_ = a.pw.CloseWithError(errDiscarded) // never fails
	<-a.done
	return nil
}

// client is the blob client of name in the container.
func (s *Store) client(name string) (*blockblob.Client, error) {
	segs, err := segments(name)
	if err != nil {
		return nil, err
	}
	return s.blob(s.url.String() + "/" + strings.Join(segs, "/"))
}

// segments escapes the parts of a blob path. An empty, "." or ".." part is
// refused: a name cannot leave the container.
func segments(p string) ([]string, error) {
	segs := strings.Split(p, "/")
	for i, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return nil, errors.New("invalid blob name " + strconv.Quote(p))
		}
		segs[i] = url.PathEscape(seg)
	}
	return segs, nil
}

// OpenArchive reads an archive by its azblob://<container>/<name> reference.
func (s *Store) OpenArchive(ref string) (io.ReadCloser, error) {
	name, ok := strings.CutPrefix(ref, "azblob://"+s.container+"/")
	if !ok || name == "" {
		return nil, errors.New("not in the backup container " + s.container)
	}
	c, err := s.client(name)
	var res blob.DownloadStreamResponse
	if err == nil {
		res, err = c.DownloadStream(context.Background(), nil)
	}
	if err != nil {
		return nil, errors.New(short(err))
	}
	return res.Body, nil
}

// short is an Azure error in one line: the SDK's own spans a dozen.
func short(err error) string {
	if re, ok := errors.AsType[*azcore.ResponseError](err); ok {
		return re.ErrorCode + " (HTTP " + strconv.Itoa(re.StatusCode) + ")"
	}
	return err.Error()
}
