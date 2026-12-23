package chatgpt

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

func encoded(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func object(v any) string {
	b, _ := json.Marshal(v)
	return encoded(b)
}

func TestIDTokenSignatures(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	other, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	point, err := ecKey.PublicKey.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	set, _ := json.Marshal(map[string]any{"keys": []any{
		map[string]any{"kty": "RSA", "kid": "rsa", "n": encoded(rsaKey.N.Bytes()), "e": encoded(big.NewInt(int64(rsaKey.E)).Bytes())},
		map[string]any{"kty": "EC", "kid": "ec", "crv": "P-256", "x": encoded(point[1:33]), "y": encoded(point[33:])}}})
	jwks, err := pyjson.Loads(set)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	sign := func(alg, kid string, signer func(text string, digest []byte) []byte) string {
		text := object(map[string]any{"alg": alg, "kid": kid}) + "." + object(map[string]any{"iss": issuer, "aud": []string{"client"}, "sub": "user",
			"nonce": "n", "exp": now.Unix() + 60, "iat": now.Unix()})
		sum := sha256.Sum256([]byte(text))
		return text + "." + encoded(signer(text, sum[:]))
	}
	pkcs := func(key *rsa.PrivateKey) func(string, []byte) []byte {
		return func(_ string, d []byte) []byte {
			sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d)
			return sig
		}
	}
	pss := func(_ string, d []byte) []byte {
		sig, _ := rsa.SignPSS(rand.Reader, rsaKey, crypto.SHA256, d, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
		return sig
	}
	ec := func(_ string, d []byte) []byte {
		r, s, _ := ecdsa.Sign(rand.Reader, ecKey, d)
		return append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	}
	mac := func(text string, _ []byte) []byte {
		h := hmac.New(sha256.New, rsaKey.N.Bytes())
		h.Write([]byte(text))
		return h.Sum(nil)
	}
	good := sign("RS256", "rsa", pkcs(rsaKey))
	parts := strings.Split(good, ".")
	forged := parts[0] + "." + object(map[string]any{"iss": issuer, "aud": "client", "sub": "someone else", "nonce": "n", "exp": now.Unix() + 60}) + "." + parts[2]
	for name, c := range map[string]struct{ token, refusal string }{
		"RS256":            {good, ""},
		"PS256":            {sign("PS256", "rsa", pss), ""},
		"ES256":            {sign("ES256", "ec", ec), ""},
		"foreign key":      {sign("RS256", "rsa", pkcs(other)), "ID token validation failed: Signature verification failed"},
		"changed claims":   {forged, "ID token validation failed: Signature verification failed"},
		"key of other alg": {sign("ES256", "rsa", ec), "ID token validation failed: Signature verification failed"},
		"unknown key":      {sign("RS256", "gone", pkcs(rsaKey)), "No unique JWKS key matches the ID token."},
		"none":             {sign("none", "rsa", func(string, []byte) []byte { return nil }), "ID token uses an unexpected algorithm: 'none'"},
		"public key HMAC":  {sign("HS256", "rsa", mac), "ID token uses an unexpected algorithm: 'HS256'"},
	} {
		who, err := validateIDToken(c.token, jwks, "client", "n", now)
		switch {
		case c.refusal == "" && (err != nil || who.subject != "user"):
			t.Errorf("%s: %+v, %v", name, who, err)
		case c.refusal != "" && (err == nil || err.Error() != c.refusal):
			t.Errorf("%s: %v", name, err)
		}
	}
}
