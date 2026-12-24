package filestore

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
	"github.com/nkopylov/hindsight-go-port/internal/config"
	"github.com/nkopylov/hindsight-go-port/internal/googleauth"
)

// GCS is a bucket in Google Cloud Storage, over its XML API as obstore uses it.
type GCS struct {
	Bucket
	unsigned bool                    // requests carry no token
	key      *googleauth.Credentials // from the settings or the GOOGLE_ variables
	keyFirst bool                    // key is used even if there are Application Default Credentials
	bearer   string

	mu  sync.Mutex
	adc *googleauth.Credentials
}

// newGCS reads the settings and, for what they leave open, the GOOGLE_ variables obstore knows. It sends no request.
func newGCS(cfg *config.StaticConfig, environ []string) (*GCS, []string, error) {
	env := environment("GOOGLE_", environ)
	warnings := env.unused("GOOGLE_", "Google Cloud Storage")
	bucket := value(cfg.FileStorageGcsBucket)
	if bucket == "" {
		return nil, warnings, errors.New("HINDSIGHT_API_FILE_STORAGE_GCS_BUCKET is required for GCS storage")
	}
	g := &GCS{bearer: env["GOOGLE_BEARER_TOKEN"], Bucket: Bucket{Storage: "Google Cloud Storage", kind: "GCS", name: bucket, backoff: firstRetry,
		create: http.Header{"Content-Type": {"application/octet-stream"}}}}
	g.service = g
	own := value(cfg.FileStorageGcsServiceAccountKey)
	g.keyFirst = own != ""
	data := []byte(cmp.Or(own, env["GOOGLE_SERVICE_ACCOUNT_KEY"]))
	var errs []error
	if file := env.get("GOOGLE_SERVICE_ACCOUNT", "GOOGLE_SERVICE_ACCOUNT_PATH"); len(data) == 0 && file != "" {
		var err error
		data, err = os.ReadFile(file)
		errs = append(errs, err)
	}
	var account struct {
		BaseURL      string `json:"gcs_base_url"`
		DisableOAuth bool   `json:"disable_oauth"`
	}
	if len(data) > 0 {
		var err error
		if g.key, err = googleauth.ServiceAccount(data); err == nil {
			err = json.Unmarshal(data, &account)
		}
		if err != nil {
			errs = append(errs, g.generic("GCP credential error: Unable to decode service account file", err))
		}
	}
	flag := func(name string) bool {
		v, err := env.flag(name)
		errs = append(errs, err)
		return v
	}
	g.unsigned = flag("GOOGLE_SKIP_SIGNATURE") || account.DisableOAuth
	g.client = newClient(flag("GOOGLE_ALLOW_INVALID_CERTIFICATES"))
	base := strings.TrimRight(cmp.Or(env["GOOGLE_BASE_URL"], account.BaseURL, "https://storage.googleapis.com"), "/")
	errs = append(errs, checkEndpoint("Google Cloud Storage", base, flag("GOOGLE_ALLOW_HTTP"), "GOOGLE_ALLOW_HTTP=true"))
	g.endpoint = base + "/" + bucket
	if err := errors.Join(errs...); err != nil {
		return nil, warnings, err
	}
	return g, warnings, nil
}

// defaults are the Application Default Credentials. They are looked for again after a failure.
func (g *GCS) defaults(ctx context.Context) (*googleauth.Credentials, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.adc == nil {
		c, err := googleauth.Load(ctx, "")
		if err != nil {
			return nil, err
		}
		g.adc = c
	}
	return g.adc, nil
}

func (g *GCS) sign(ctx context.Context, r *http.Request, _ []byte) error {
	if g.unsigned {
		return nil
	}
	creds := g.key
	if !g.keyFirst {
		adc, err := g.defaults(ctx)
		if err == nil {
			h, err := adc.Header()
			r.Header.Set("Authorization", h.Get("Authorization"))
			return err
		}
		if g.key == nil && g.bearer == "" {
			return err
		}
	}
	if g.bearer != "" {
		r.Header.Set("Authorization", "Bearer "+g.bearer)
		return nil
	}
	h, err := creds.Header()
	r.Header.Set("Authorization", h.Get("Authorization"))
	return err
}

func (g *GCS) multipart(ctx context.Context, key string, part *bytes.Buffer, r io.Reader, size int64) error {
	return g.multipartXML(ctx, key, part, r, size)
}

func (g *GCS) list(ctx context.Context, prefix, after string) ([]string, string, error) {
	return g.listXML(ctx, prefix, after)
}

func (g *GCS) deleteAll(ctx context.Context, paths []string) error {
	group, ctx := errgroup.WithContext(ctx)
	group.SetLimit(10)
	for _, p := range paths {
		group.Go(func() error {
			_, _, err := g.object(ctx, p, &request{method: http.MethodDelete})
			return ignoreMissing(err)
		})
	}
	return group.Wait()
}

// DownloadURL is a signed URL.
func (g *GCS) DownloadURL(ctx context.Context, key string) (string, error) {
	path, err := objectPath(key)
	if err != nil {
		return "", err
	}
	creds := g.key
	if creds == nil {
		if g.unsigned {
			return g.url(path, nil), nil
		}
		if creds, err = g.defaults(ctx); err != nil {
			return "", g.generic("", err)
		}
	}
	u, err := g.signedURL(ctx, creds, path, clock.Real{}.Now())
	if err != nil {
		return "", g.generic("", err)
	}
	return u, nil
}

// signedURL follows Google's V4 signing process.
func (g *GCS) signedURL(ctx context.Context, creds *googleauth.Credentials, path string, now time.Time) (string, error) {
	email, err := creds.Email()
	if err != nil {
		return "", err
	}
	at := now.UTC().Format("20060102T150405Z")
	scope := at[:8] + "/auto/storage/goog4_request"
	u, err := url.Parse(g.url(path, url.Values{
		"X-Goog-Algorithm":     {"GOOG4-RSA-SHA256"},
		"X-Goog-Credential":    {email + "/" + scope},
		"X-Goog-Date":          {at},
		"X-Goog-Expires":       {strconv.Itoa(int(downloadURLFor.Seconds()))},
		"X-Goog-SignedHeaders": {"host"},
	}))
	if err != nil {
		return "", err
	}
	canonical := sha256.Sum256([]byte("GET\n" + u.EscapedPath() + "\n" + u.RawQuery + "\nhost:" + u.Host + "\n\nhost\nUNSIGNED-PAYLOAD"))
	signature, err := creds.Sign(ctx, email, []byte("GOOG4-RSA-SHA256\n"+at+"\n"+scope+"\n"+hex.EncodeToString(canonical[:])))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s&X-Goog-Signature=%x", u, signature), nil
}
