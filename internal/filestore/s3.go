package filestore

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

	"github.com/nkopylov/hindsight-go-port/internal/clock"
)

const (
	emptySHA256  = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsignedBody = "UNSIGNED-PAYLOAD"
	s3Namespace  = "http://s3.amazonaws.com/doc/2006-03-01/"
)

// S3 is a bucket in S3. It is not the client of the AWS SDK, which adds 4 MB to the binary.
type S3 struct {
	Bucket
	region string
	creds  aws.CredentialsProvider // nil: requests are not signed
	signer *v4.Signer

	unsignedPayload, requestPayer, singleDelete bool
}

func (s *S3) sign(ctx context.Context, r *http.Request, body []byte) error {
	hash := emptySHA256
	if s.unsignedPayload {
		hash = unsignedBody
	} else if len(body) > 0 {
		sum := sha256.Sum256(body)
		hash = hex.EncodeToString(sum[:])
	}
	r.Header.Set("X-Amz-Content-Sha256", hash)
	if s.requestPayer {
		r.Header.Set("X-Amz-Request-Payer", "requester")
	}
	if s.creds == nil {
		return nil
	}
	creds, err := s.creds.Retrieve(ctx)
	if err != nil {
		return err
	}
	return s.signer.SignHTTP(ctx, creds, r, hash, "s3", s.region, clock.Real{}.Now())
}

func (s *S3) multipart(ctx context.Context, key string, part *bytes.Buffer, r io.Reader, size int64) error {
	return s.multipartXML(ctx, key, part, r, size)
}

func (s *S3) list(ctx context.Context, prefix, after string) ([]string, string, error) {
	return s.listXML(ctx, prefix, after)
}

func (s *S3) deleteAll(ctx context.Context, paths []string) error {
	if s.singleDelete {
		for _, p := range paths {
			if _, _, err := s.object(ctx, p, &request{method: http.MethodDelete}); err != nil {
				return err
			}
		}
		return nil
	}
	type object struct{ Key string }
	list := struct {
		XMLName xml.Name `xml:"Delete"`
		NS      string   `xml:"xmlns,attr"`
		Object  []object
	}{NS: s3Namespace}
	for _, p := range paths {
		list.Object = append(list.Object, object{p})
	}
	body, err := xml.Marshal(list)
	if err != nil {
		return err
	}
	// Servers differ in which of the two digests they insist on.
	sum, md := sha256.Sum256(body), md5.Sum(body)
	_, answer, err := s.send(ctx, &request{method: http.MethodPost, query: url.Values{"delete": {""}}, body: body, bodyFails: true,
		header: http.Header{
			"Content-Type":          {"application/xml"},
			"Content-Md5":           {base64.StdEncoding.EncodeToString(md[:])},
			"X-Amz-Checksum-Sha256": {base64.StdEncoding.EncodeToString(sum[:])},
		}})
	if err != nil {
		return s.named(strings.Join(paths, ","), err)
	}
	var result struct {
		XMLName xml.Name `xml:"DeleteResult"`
		Error   []struct{ Key, Code, Message string }
	}
	if err := s.parseXML("DeleteObjects", answer, &result); err != nil {
		return err
	}
	if len(result.Error) > 0 {
		e := result.Error[0]
		return s.generic("", fmt.Errorf("DeleteObjects request failed for key %s: %s (code: %s)", e.Key, e.Message, e.Code))
	}
	return nil
}

// DownloadURL is a presigned URL.
func (s *S3) DownloadURL(ctx context.Context, key string) (string, error) {
	path, err := objectPath(key)
	if err != nil {
		return "", err
	}
	if s.creds == nil {
		return s.url(path, nil), nil
	}
	creds, err := s.creds.Retrieve(ctx)
	if err != nil {
		return "", s.generic("", err)
	}
	query := url.Values{"X-Amz-Expires": {strconv.Itoa(int(downloadURLFor.Seconds()))}}
	if s.requestPayer {
		query.Set("x-amz-request-payer", "requester")
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, s.url(path, query), nil)
	if err != nil {
		return "", err
	}
	signed, _, err := s.signer.PresignHTTP(ctx, creds, r, unsignedBody, "s3", s.region, clock.Real{}.Now())
	return signed, err
}
