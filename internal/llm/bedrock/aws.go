package bedrock

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
)

const defaultRegion = "us-west-2"

// signer authorizes requests: with a Bedrock API key as a bearer token, else with the credentials of the usual
// AWS chain, which the SDK refreshes.
type signer struct {
	key    string
	region string
	creds  aws.CredentialsProvider
}

func newSigner(key, region string) (signer, error) {
	s := signer{key: cmp.Or(key, os.Getenv("AWS_BEARER_TOKEN_BEDROCK"))}
	region = cmp.Or(region, os.Getenv("AWS_REGION_NAME"))
	cfg, err := config.LoadDefaultConfig(context.Background())
	if err != nil {
		return s, err
	}
	s.region = cmp.Or(region, cfg.Region, defaultRegion)
	s.creds = cfg.Credentials
	return s, nil
}

var dnsSuffixes = [][2]string{{"cn-", "amazonaws.com.cn"}, {"us-isob-", "sc2s.sgov.gov"}, {"us-isof-", "csp.hci.ic.gov"},
	{"us-iso-", "c2s.ic.gov"}, {"eu-isoe-", "cloud.adc-e.uk"}}

func endpoint(base, region, model string) string {
	suffix := "amazonaws.com"
	for _, s := range dnsSuffixes {
		if strings.HasPrefix(region, s[0]) {
			suffix = s[1]
			break
		}
	}
	base = cmp.Or(os.Getenv("AWS_BEDROCK_RUNTIME_ENDPOINT"), base, "https://bedrock-runtime."+region+"."+suffix)
	return base + "/model/" + url.QueryEscape(model) + "/converse"
}

// authorize sets the authorization headers of r, whose body is payload. r must not have its body or the
// configured headers yet: the reference signs neither the length nor those.
func (s signer) authorize(ctx context.Context, r *http.Request, payload []byte, now time.Time) error {
	if s.key != "" {
		r.Header.Set("Authorization", "Bearer "+s.key)
		return nil
	}
	creds, err := s.creds.Retrieve(ctx)
	if err != nil {
		var ne net.Error
		if ctx.Err() != nil || errors.As(err, &ne) {
			return err
		}
		return &llm.StatusError{Status: http.StatusUnauthorized, Class: "AuthenticationError", SDK: sdk,
			Msg: "litellm.AuthenticationError: BedrockException Invalid Authentication - " + err.Error(), Err: err}
	}
	sum := sha256.Sum256(payload)
	return v4.NewSigner().SignHTTP(ctx, creds, r, hex.EncodeToString(sum[:]), "bedrock", s.region, now)
}
