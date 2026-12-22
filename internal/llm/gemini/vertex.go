package gemini

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/nkopylov/hindsight-go-port/internal/llm"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const (
	// VertexProvider is the provider name of the same models on Google Cloud.
	VertexProvider = "vertexai"

	vertexBaseURLEnv    = "GOOGLE_VERTEX_BASE_URL"
	vertexAPIVersion    = "v1beta1"
	vertexDefaultRegion = "us-central1"
	quotaProjectEnv     = "GOOGLE_CLOUD_QUOTA_PROJECT"
	cloudPlatformScope  = "https://www.googleapis.com/auth/cloud-platform"
	tokenAttempts       = 3
)

// Vertex is where a Vertex AI call goes and how it signs in.
type Vertex struct {
	Project string
	// Region is the location; "" is us-central1.
	Region string
	// KeyFile is a service account's key; "" uses the application default credentials.
	KeyFile string
}

func (v *Vertex) baseURL() string {
	switch region := v.region(); region {
	case "global":
		return "https://aiplatform.googleapis.com/"
	case "us", "eu":
		return "https://aiplatform." + region + ".rep.googleapis.com/"
	default:
		return "https://" + region + "-aiplatform.googleapis.com/"
	}
}

func (v *Vertex) region() string { return cmp.Or(v.Region, vertexDefaultRegion) }

func (v *Vertex) modelPath(model string) string {
	if strings.HasPrefix(model, "projects/") {
		return model
	}
	if !strings.HasPrefix(model, "models/") && !strings.HasPrefix(model, "publishers/") {
		publisher, name, ok := strings.Cut(model, "/")
		if !ok {
			publisher, name = "google", model
		}
		model = "publishers/" + publisher + "/models/" + name
	}
	return "projects/" + v.Project + "/locations/" + v.region() + "/" + model
}

// signIn holds the credentials of a Vertex AI provider. The default ones are looked up on the first request.
type signIn struct {
	ctx context.Context

	mu           sync.Mutex
	source       oauth2.TokenSource
	quotaProject string
}

func newSignIn(keyFile string, timeout float64) (*signIn, error) {
	client := &http.Client{Timeout: time.Duration(timeout * float64(time.Second))}
	s := &signIn{ctx: context.WithValue(context.Background(), oauth2.HTTPClient, client)}
	if keyFile == "" {
		return s, nil
	}
	key, err := os.ReadFile(keyFile)
	if err != nil {
		return nil, fmt.Errorf("HINDSIGHT_API_LLM_VERTEXAI_SERVICE_ACCOUNT_KEY: %w", err)
	}
	creds, err := google.CredentialsFromJSONWithType(s.ctx, key, google.ServiceAccount, cloudPlatformScope)
	if err != nil {
		return nil, fmt.Errorf("HINDSIGHT_API_LLM_VERTEXAI_SERVICE_ACCOUNT_KEY: %w", err)
	}
	s.source = creds.TokenSource
	return s, nil
}

func (s *signIn) tokenSource() (oauth2.TokenSource, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.source == nil {
		creds, err := google.FindDefaultCredentials(s.ctx, cloudPlatformScope)
		if err != nil {
			return nil, openaicompat.PyError("DefaultCredentialsError", err.Error())
		}
		file, _ := pyjson.Loads(creds.JSON)
		quota, _ := get(file, "quota_project_id").(string)
		s.source, s.quotaProject = creds.TokenSource, cmp.Or(os.Getenv(quotaProjectEnv), quota)
	}
	return s.source, nil
}

var retriedTokenStatuses = []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusServiceUnavailable}

func refreshError(refused *oauth2.RetrieveError) error {
	body, err := pyjson.Loads(refused.Body)
	if err != nil {
		return openaicompat.PyError("RefreshError", string(refused.Body))
	}
	text, err := pyfmt.Repr(openaicompat.PyStr(get(body, "error")) + ": " + openaicompat.PyStr(get(body, "error_description")))
	if err != nil {
		return err
	}
	return openaicompat.PyError("RefreshError", "("+text+", "+openaicompat.PyStr(body)+")")
}

// vertexHeaders adds the sign-in headers of a request, with a token that is still valid, to h.
func (l *LLM) vertexHeaders(ctx context.Context, h http.Header) error {
	source, err := l.signIn.tokenSource()
	if err != nil {
		return err
	}
	var token *oauth2.Token
	for attempt := range tokenAttempts {
		if token, err = source.Token(); err == nil {
			break
		}
		var refused *oauth2.RetrieveError
		if !errors.As(err, &refused) {
			return &llm.TransportError{Class: "TransportError", Msg: err.Error(), Err: err}
		}
		if attempt == tokenAttempts-1 || !slices.Contains(retriedTokenStatuses, refused.Response.StatusCode) {
			return refreshError(refused)
		}
		if err := l.sleep(ctx, exponential(attempt, 1, 60)); err != nil {
			return err
		}
	}
	h.Set("Authorization", "Bearer "+token.AccessToken)
	if p := l.signIn.quotaProject; p != "" {
		h.Set("X-Goog-User-Project", p)
	}
	return nil
}
