package filestore

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/config"
)

const (
	azureEmulatorAccount = "devstoreaccount1"
	azureEmulatorKey     = "Eby8vdM02xNOcqFlqUwJPLlmEtlCDXJ1OUzFT50uSRZ6IFsuFq2UVErCz4I6tq/K1SZFPTOtr/KBHBeksoGMGw==" // public
	azureIMDS            = "http://169.254.169.254/metadata/identity/oauth2/token"
)

var azureCredentialTypes = []string{"auto", "bearer_token", "access_key", "client_secret", "workload_identity", "sas_token", "azure_cli", "managed_identity"}

// newAzure reads the settings and, for what they leave open, the AZURE_ variables obstore knows. It sends no request.
func newAzure(cfg *config.StaticConfig, environ []string) (*Azure, []string, error) {
	env := environment("AZURE_", environ)
	for _, name := range []string{"IDENTITY_ENDPOINT", "IDENTITY_HEADER", "AZURITE_BLOB_STORAGE_URL"} {
		env[name] = environment(name, environ)[name]
	}
	warnings := env.unused("AZURE_", "Azure")
	container := value(cfg.FileStorageAzureContainer)
	if container == "" {
		return nil, warnings, errors.New("HINDSIGHT_API_FILE_STORAGE_AZURE_CONTAINER is required for Azure storage")
	}
	a := &Azure{account: cmp.Or(value(cfg.FileStorageAzureAccountName), env["AZURE_STORAGE_ACCOUNT_NAME"]),
		Bucket: Bucket{Storage: "Azure", kind: "MicrosoftAzure", name: container, backoff: firstRetry}}
	a.service = a
	var errs []error
	fail := func(format string, args ...any) { errs = append(errs, a.generic("", fmt.Errorf(format, args...))) }
	flag := func(name string) bool {
		v, err := env.flag(name)
		errs = append(errs, err)
		return v
	}
	for _, name := range []string{"AZURE_USE_FABRIC_ENDPOINT", "AZURE_USE_AZURE_CLI"} {
		if flag(name) {
			errs = append(errs, errors.New(name+" is not supported"))
		}
	}
	a.client = newClient(flag("AZURE_ALLOW_INVALID_CERTIFICATES"))
	key := cmp.Or(value(cfg.FileStorageAzureAccountKey), env.get("AZURE_STORAGE_ACCOUNT_KEY", "AZURE_STORAGE_ACCESS_KEY", "AZURE_STORAGE_MASTER_KEY"))
	allowHTTP := flag("AZURE_ALLOW_HTTP")
	if flag("AZURE_STORAGE_USE_EMULATOR") {
		a.account, key, allowHTTP = cmp.Or(a.account, azureEmulatorAccount), cmp.Or(key, azureEmulatorKey), true
		a.accountAt = strings.TrimRight(cmp.Or(env["AZURITE_BLOB_STORAGE_URL"], "http://127.0.0.1:10000"), "/") + "/" + a.account
	} else {
		a.accountAt = strings.TrimRight(cmp.Or(env.get("AZURE_STORAGE_ENDPOINT", "AZURE_ENDPOINT"), "https://"+a.account+".blob.core.windows.net"), "/")
	}
	if a.account == "" {
		fail("Account must be specified")
	}
	a.endpoint = a.accountAt + "/" + container
	errs = append(errs, checkEndpoint("Azure", a.accountAt, allowHTTP, "AZURE_ALLOW_HTTP=true"), a.setEncryption(env["AZURE_STORAGE_ENCRYPTION_KEY"]))
	skip := flag("AZURE_SKIP_SIGNATURE")
	if !skip {
		if err := a.credentials(env, key); err != nil {
			fail("%w", err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, warnings, err
	}
	return a, warnings, nil
}

// credentials takes the first kind that is configured, in obstore's order, or the one AZURE_CREDENTIAL_TYPE names.
func (a *Azure) credentials(env vars, key string) error {
	kind := cmp.Or(strings.ToLower(env["AZURE_CREDENTIAL_TYPE"]), "auto")
	switch {
	case !slices.Contains(azureCredentialTypes, kind):
		return fmt.Errorf("Unknown credential type: '%s'. Supported values: %s", kind, strings.Join(azureCredentialTypes, ", ")) //nolint:staticcheck // obstore's text
	case kind == "azure_cli":
		return errors.New("the credential type azure_cli is not supported")
	}
	token := env["AZURE_STORAGE_TOKEN"]
	client, tenant := env.get("AZURE_STORAGE_CLIENT_ID", "AZURE_CLIENT_ID"),
		env.get("AZURE_STORAGE_TENANT_ID", "AZURE_STORAGE_AUTHORITY_ID", "AZURE_TENANT_ID", "AZURE_AUTHORITY_ID")
	secret, file := env.get("AZURE_STORAGE_CLIENT_SECRET", "AZURE_CLIENT_SECRET"), env["AZURE_FEDERATED_TOKEN_FILE"]
	sas := env.get("AZURE_STORAGE_SAS_KEY", "AZURE_STORAGE_SAS_TOKEN")
	authority := cmp.Or(env.get("AZURE_STORAGE_AUTHORITY_HOST", "AZURE_AUTHORITY_HOST"), "https://login.microsoftonline.com")
	is := func(name string, configured bool) bool { return configured && (kind == "auto" || kind == name) }
	switch {
	case is("bearer_token", token != ""):
		a.bearer = func(context.Context) (string, error) { return token, nil }
	case is("access_key", key != ""):
		raw, err := base64.StdEncoding.DecodeString(key)
		if err != nil {
			return fmt.Errorf("Invalid Access Key: %w", err) //nolint:staticcheck // obstore's text
		}
		a.key = raw
	case is("workload_identity", client != "" && tenant != "" && file != ""):
		a.bearer = a.login(authority, tenant, client, "", file)
	case is("client_secret", client != "" && tenant != "" && secret != ""):
		a.bearer = a.login(authority, tenant, client, secret, "")
	case is("sas_token", sas != ""):
		query, err := url.ParseQuery(strings.TrimPrefix(sas, "?"))
		if err != nil {
			return errors.New("AZURE_STORAGE_SAS_TOKEN is not a query string") // the error would show it
		}
		for name, v := range query {
			if name == "" || slices.Contains(v, "") {
				return errors.New("Missing component in SAS query pair") //nolint:staticcheck // obstore's text
			}
		}
		a.sas = query
	case kind == "auto" || kind == "managed_identity":
		id, idValue := "client_id", client
		if v := env["AZURE_OBJECT_ID"]; v != "" {
			id, idValue = "object_id", v
		}
		if v := env["AZURE_MSI_RESOURCE_ID"]; v != "" {
			id, idValue = "msi_res_id", v
		}
		endpoint := cmp.Or(env.get("AZURE_MSI_ENDPOINT", "AZURE_IDENTITY_ENDPOINT", "IDENTITY_ENDPOINT"), azureIMDS)
		a.bearer = a.managedIdentity(endpoint, env["IDENTITY_HEADER"], id, idValue)
	default:
		return fmt.Errorf("Credential type '%s' was requested but required configuration is missing", kind) //nolint:staticcheck // obstore's text
	}
	return nil
}

func (a *Azure) setEncryption(key string) error {
	a.create = http.Header{"X-Ms-Blob-Type": {"BlockBlob"}}
	if key == "" {
		return nil
	}
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return errors.New("AZURE_STORAGE_ENCRYPTION_KEY is not a 256-bit key in base64")
	}
	sum := sha256.Sum256(raw)
	a.encrypted = true
	a.read = http.Header{"X-Ms-Encryption-Key": {key}, "X-Ms-Encryption-Key-Sha256": {base64.StdEncoding.EncodeToString(sum[:])},
		"X-Ms-Encryption-Algorithm": {"AES256"}}
	for name, v := range a.read {
		a.create[name] = v
	}
	return nil
}
