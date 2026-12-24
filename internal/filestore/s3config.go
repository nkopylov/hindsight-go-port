package filestore

import (
	"cmp"
	"crypto/md5"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/credentials/ec2rolecreds"
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

// newS3 reads the settings and, for what they leave open, the AWS_ variables obstore knows. Those are fewer than the AWS
// SDKs know: no profiles and no ~/.aws.
func newS3(cfg *config.StaticConfig, environ []string) (*S3, []string, error) {
	env := environment("AWS_", environ)
	warnings := env.unused("AWS_", "S3", "CHECKSUM_ALGORITHM")
	bucket := aws.ToString(cfg.FileStorageS3Bucket)
	if bucket == "" {
		return nil, warnings, errors.New("HINDSIGHT_API_FILE_STORAGE_S3_BUCKET is required for S3 storage")
	}
	s := &S3{
		Bucket: Bucket{Storage: "S3", kind: "S3", name: bucket, xmlns: s3Namespace, backoff: firstRetry},
		region: cmp.Or(aws.ToString(cfg.FileStorageS3Region), env.get("AWS_REGION", "AWS_DEFAULT_REGION"), "us-east-1"),
		signer: v4.NewSigner(func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true }),
	}
	s.service = s
	var errs []error
	flag := func(name string) bool {
		v, err := env.flag(name)
		errs = append(errs, err)
		return v
	}
	if flag("AWS_S3_EXPRESS") {
		errs = append(errs, errors.New("AWS_S3_EXPRESS: directory buckets (S3 Express One Zone) are not supported"))
	}
	s.unsignedPayload, s.singleDelete = flag("AWS_UNSIGNED_PAYLOAD"), flag("AWS_DISABLE_BULK_DELETE")
	if s.requestPayer = strings.EqualFold(env["AWS_REQUEST_PAYER"], "requester"); !s.requestPayer {
		s.requestPayer = flag("AWS_REQUEST_PAYER")
	}
	s.client = newClient(flag("AWS_ALLOW_INVALID_CERTIFICATES"))

	own := aws.ToString(cfg.FileStorageS3Endpoint)
	endpoint := strings.TrimRight(cmp.Or(env["AWS_ENDPOINT_URL_S3"], own, env.get("AWS_ENDPOINT_URL", "AWS_ENDPOINT")), "/")
	switch hosted := flag("AWS_VIRTUAL_HOSTED_STYLE_REQUEST"); {
	case endpoint != "" && hosted: // names the bucket already
		s.endpoint = endpoint
	case endpoint != "":
		s.endpoint = endpoint + "/" + bucket
	case hosted:
		s.endpoint = "https://" + bucket + ".s3." + s.region + ".amazonaws.com"
	default:
		s.endpoint = "https://s3." + s.region + ".amazonaws.com/" + bucket
	}
	allowHTTP := flag("AWS_ALLOW_HTTP") || strings.HasPrefix(own, "http://")
	errs = append(errs, checkEndpoint("S3", cmp.Or(endpoint, s.endpoint), allowHTTP, "HINDSIGHT_API_FILE_STORAGE_S3_ENDPOINT to it, or AWS_ALLOW_HTTP=true"))
	errs = append(errs, s.setEncryption(env))
	if !flag("AWS_SKIP_SIGNATURE") {
		creds, err := s.credentials(cfg, env, flag("AWS_IMDSV1_FALLBACK"))
		errs = append(errs, err)
		s.creds = creds
	}
	if err := errors.Join(errs...); err != nil {
		return nil, warnings, err
	}
	return s, warnings, nil
}

// credentials takes the first source that is configured, in obstore's order.
func (s *S3) credentials(cfg *config.StaticConfig, env vars, imdsV1 bool) (aws.CredentialsProvider, error) {
	id := cmp.Or(aws.ToString(cfg.FileStorageS3AccessKeyID), env["AWS_ACCESS_KEY_ID"])
	secret := cmp.Or(aws.ToString(cfg.FileStorageS3SecretAccessKey), env["AWS_SECRET_ACCESS_KEY"])
	switch {
	case id != "" && secret != "":
		return credentials.NewStaticCredentialsProvider(id, secret, env.get("AWS_SESSION_TOKEN", "AWS_TOKEN")), nil
	case id != "":
		return nil, errors.New("Generic S3 error: Missing SecretAccessKey") //nolint:staticcheck // obstore's text
	case secret != "":
		return nil, errors.New("Generic S3 error: Missing AccessKeyId") //nolint:staticcheck // obstore's text
	}
	var p aws.CredentialsProvider
	if file, role := env["AWS_WEB_IDENTITY_TOKEN_FILE"], env["AWS_ROLE_ARN"]; file != "" && role != "" {
		client := sts.New(sts.Options{Region: s.region}, func(o *sts.Options) {
			if u := env["AWS_ENDPOINT_URL_STS"]; u != "" {
				o.BaseEndpoint = &u
			}
		})
		p = stscreds.NewWebIdentityRoleProvider(client, role, stscreds.IdentityTokenFile(file), func(o *stscreds.WebIdentityRoleOptions) {
			o.RoleSessionName = cmp.Or(env["AWS_ROLE_SESSION_NAME"], "WebIdentitySession")
		})
	} else if uri := env["AWS_CONTAINER_CREDENTIALS_RELATIVE_URI"]; uri != "" {
		p = endpointcreds.New("http://169.254.170.2" + uri)
	} else if uri, file := env["AWS_CONTAINER_CREDENTIALS_FULL_URI"], env["AWS_CONTAINER_AUTHORIZATION_TOKEN_FILE"]; uri != "" && file != "" {
		p = endpointcreds.New(uri, func(o *endpointcreds.Options) {
			o.AuthorizationTokenProvider = endpointcreds.TokenProviderFunc(func() (string, error) {
				b, err := os.ReadFile(file)
				return string(b), err
			})
		})
	} else {
		p = ec2rolecreds.New(func(o *ec2rolecreds.Options) {
			o.Client = imds.New(imds.Options{Endpoint: env["AWS_METADATA_ENDPOINT"], EnableFallback: aws.BoolTernary(imdsV1)})
		})
	}
	return aws.NewCredentialsCache(p, func(o *aws.CredentialsCacheOptions) { o.ExpiryWindow = 5 * time.Minute }), nil
}

func (s *S3) setEncryption(env vars) error {
	h := http.Header{}
	switch kind := env["AWS_SERVER_SIDE_ENCRYPTION"]; {
	case kind == "":
	case slices.Contains([]string{"AES256", "aws:kms", "aws:kms:dsse"}, kind):
		h.Set("X-Amz-Server-Side-Encryption", kind)
		if id := env["AWS_SSE_KMS_KEY_ID"]; id != "" {
			h.Set("X-Amz-Server-Side-Encryption-Aws-Kms-Key-Id", id)
		}
		if env["AWS_SSE_BUCKET_KEY_ENABLED"] != "" {
			on, err := env.flag("AWS_SSE_BUCKET_KEY_ENABLED")
			if err != nil {
				return err
			}
			h.Set("X-Amz-Server-Side-Encryption-Bucket-Key-Enabled", fmt.Sprint(on))
		}
	case kind == "sse-c":
		key := env["AWS_SSE_CUSTOMER_KEY_BASE64"]
		raw, err := base64.StdEncoding.DecodeString(key)
		if err != nil || len(raw) != 32 {
			return errors.New("AWS_SSE_CUSTOMER_KEY_BASE64 is not a 256-bit key in base64")
		}
		sum := md5.Sum(raw)
		h.Set("X-Amz-Server-Side-Encryption-Customer-Algorithm", "AES256")
		h.Set("X-Amz-Server-Side-Encryption-Customer-Key", key)
		h.Set("X-Amz-Server-Side-Encryption-Customer-Key-Md5", base64.StdEncoding.EncodeToString(sum[:]))
		s.read = h
	default:
		return fmt.Errorf("Invalid encryption type: %s. Valid values are \"AES256\", \"sse:kms\", \"sse:kms:dsse\" and \"sse-c\".", kind) //nolint:staticcheck // obstore's text
	}
	s.create = h
	return nil
}
