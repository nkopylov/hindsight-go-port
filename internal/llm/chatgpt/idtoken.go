package chatgpt

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	_ "crypto/sha256" // the hashes of the accepted algorithms
	_ "crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"math/big"
	"strings"
	"time"

	"github.com/nkopylov/hindsight-go-port/internal/llm/oauthstore"
	"github.com/nkopylov/hindsight-go-port/internal/llm/openaicompat"
	"github.com/nkopylov/hindsight-go-port/internal/pyfmt"
	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

const idTokenLeeway = 60

var algorithms = map[string]crypto.Hash{
	"RS256": crypto.SHA256, "RS384": crypto.SHA384, "RS512": crypto.SHA512,
	"PS256": crypto.SHA256, "PS384": crypto.SHA384, "PS512": crypto.SHA512,
	"ES256": crypto.SHA256, "ES384": crypto.SHA384,
}

func decodeSegment(s string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
}

// publicKey is a key of a JWKS as an *rsa.PublicKey or *ecdsa.PublicKey, nil for one that is not usable.
func publicKey(jwk any) crypto.PublicKey {
	part := func(key string) []byte {
		b, _ := decodeSegment(oauthstore.Str(jwk, key))
		return b
	}
	switch oauthstore.Str(jwk, "kty") {
	case "RSA":
		n, e := new(big.Int).SetBytes(part("n")), new(big.Int).SetBytes(part("e"))
		if n.Sign() > 0 && e.IsInt64() && e.Int64() > 1 && e.Int64() < 1<<31 {
			return &rsa.PublicKey{N: n, E: int(e.Int64())}
		}
	case "EC":
		curve := map[string]elliptic.Curve{"P-256": elliptic.P256(), "P-384": elliptic.P384()}[oauthstore.Str(jwk, "crv")]
		if curve == nil {
			return nil
		}
		x, y := part("x"), part("y")
		if size := (curve.Params().BitSize + 7) / 8; len(x) != size || len(y) != size {
			return nil
		}
		if key, err := ecdsa.ParseUncompressedPublicKey(curve, append(append([]byte{4}, x...), y...)); err == nil {
			return key
		}
	}
	return nil
}

func verified(key crypto.PublicKey, alg string, signed string, signature []byte) bool {
	hash := algorithms[alg]
	h := hash.New()
	h.Write([]byte(signed))
	digest := h.Sum(nil)
	switch k := key.(type) {
	case *rsa.PublicKey:
		switch alg[:2] {
		case "RS":
			return rsa.VerifyPKCS1v15(k, hash, digest, signature) == nil
		case "PS":
			return rsa.VerifyPSS(k, hash, digest, signature, &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash}) == nil
		}
	case *ecdsa.PublicKey:
		size := (k.Curve.Params().BitSize + 7) / 8
		if alg[:2] != "ES" || size != hash.Size() || len(signature) != 2*size {
			return false
		}
		return ecdsa.Verify(k, digest, new(big.Int).SetBytes(signature[:size]), new(big.Int).SetBytes(signature[size:]))
	}
	return false
}

type claims struct{ subject, email string }

// validateIDToken checks the signature, issuer, audience, times and nonce of token.
func validateIDToken(token string, jwks any, clientID, nonce string, now time.Time) (claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims{}, authError("ID token or JWKS unreadable: Not enough segments")
	}
	var decoded [3][]byte
	for i, p := range parts {
		var err error
		if decoded[i], err = decodeSegment(p); err != nil {
			return claims{}, authError("ID token or JWKS unreadable: Invalid base64 in the token")
		}
	}
	header, payload := oauthstore.Object(string(decoded[0])), oauthstore.Object(string(decoded[1]))
	if header == nil {
		return claims{}, authError("ID token or JWKS unreadable: Invalid header string")
	}
	keys, _ := oauthstore.Get(jwks, "keys").([]any)
	kid := oauthstore.Str(header, "kid")
	var usable, candidates []crypto.PublicKey
	for _, jwk := range keys {
		key := publicKey(jwk)
		if key == nil {
			continue
		}
		usable = append(usable, key)
		if kid == "" || oauthstore.Str(jwk, "kid") == kid {
			candidates = append(candidates, key)
		}
	}
	if usable == nil {
		return claims{}, authError("ID token or JWKS unreadable: The JWK Set did not contain any usable keys")
	}
	alg := oauthstore.Get(header, "alg")
	name, _ := alg.(string)
	if algorithms[name] == 0 {
		quoted := "None"
		if alg != nil {
			quoted, _ = pyfmt.Repr(openaicompat.PyStr(alg))
		}
		return claims{}, authError("ID token uses an unexpected algorithm: %s", quoted)
	}
	if len(candidates) != 1 {
		return claims{}, authError("No unique JWKS key matches the ID token.")
	}
	if reason := refusal(candidates[0], name, parts[0]+"."+parts[1], decoded[2], payload, clientID, float64(now.UnixMicro())/1e6); reason != "" {
		return claims{}, authError("ID token validation failed: %s", reason)
	}
	if subtle.ConstantTimeCompare([]byte(oauthstore.Str(payload, "nonce")), []byte(nonce)) != 1 {
		return claims{}, authError("ID token nonce did not match this sign-in attempt.")
	}
	return claims{subject: oauthstore.Str(payload, "sub"), email: oauthstore.Str(payload, "email")}, nil
}

// refusal is why the token does not count, "" when it does.
func refusal(key crypto.PublicKey, alg, signed string, signature []byte, payload *pyjson.OrderedMap, clientID string, now float64) string {
	if !verified(key, alg, signed, signature) {
		return "Signature verification failed"
	}
	if payload == nil {
		return "Invalid payload string"
	}
	for _, name := range []string{"exp", "iss", "aud", "sub"} {
		if oauthstore.Get(payload, name) == nil {
			return `Token is missing the "` + name + `" claim`
		}
	}
	for _, c := range []struct{ name, invalid, early string }{
		{"iat", "Issued At claim (iat) must be an integer.", "The token is not yet valid (iat)"},
		{"nbf", "Not Before claim (nbf) must be an integer.", "The token is not yet valid (nbf)"},
		{"exp", "Expiration Time claim (exp) must be an integer.", ""},
	} {
		v, present := payload.Get(c.name)
		at := number(v)
		switch {
		case !present:
		case at == nil:
			return c.invalid
		case c.early != "" && *at > now+idTokenLeeway:
			return c.early
		case c.early == "" && *at <= now-idTokenLeeway:
			return "Signature has expired"
		}
	}
	if oauthstore.Get(payload, "iss") != issuer {
		return "Invalid issuer"
	}
	matches := false
	switch aud := oauthstore.Get(payload, "aud").(type) {
	case string:
		matches = aud == clientID
	case []any:
		for _, a := range aud {
			if _, ok := a.(string); !ok {
				return "Invalid claim format in token"
			}
			matches = matches || a == clientID
		}
	default:
		return "Invalid claim format in token"
	}
	if !matches {
		return "Audience doesn't match"
	}
	if _, ok := oauthstore.Get(payload, "sub").(string); !ok {
		return "Subject must be a string"
	}
	return ""
}
