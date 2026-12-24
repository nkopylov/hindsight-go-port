package apikey

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/nkopylov/hindsight-go-port/internal/pyjson"
)

// Supabase signs with RS256 or ES256. The checks, their order and the texts are those of PyJWT, which Hindsight uses.

const (
	audience   = "authenticated"
	coordinate = 32 // bytes of a P-256 number
)

var errToken = refused("Invalid token")

func failed(format string, args ...any) error {
	return refused("Token verification failed: "+format, args...)
}

// parseKeys reads a JWK set. A key of another kind than Supabase's is left out: no token can be signed with it.
func parseKeys(body []byte) (map[string]any, error) {
	v, err := pyjson.Loads(body)
	if err != nil {
		return nil, err
	}
	set, ok := v.(*pyjson.OrderedMap)
	if !ok {
		return nil, errors.New("the key set is not an object")
	}
	list, _ := set.Get("keys")
	entries, _ := list.([]any)
	keys := map[string]any{}
	for _, e := range entries {
		jwk, ok := e.(*pyjson.OrderedMap)
		if !ok {
			return nil, errors.New("a key is not an object")
		}
		kid := text(jwk, "kid")
		if kid == "" {
			continue
		}
		k, err := publicKey(jwk)
		if err != nil {
			slog.Warn(fmt.Sprintf("Signing key %s is not usable: %v", kid, err))
			continue
		}
		keys[kid] = k
	}
	return keys, nil
}

func text(m *pyjson.OrderedMap, name string) string {
	v, _ := m.Get(name)
	s, _ := v.(string)
	return s
}

func publicKey(jwk *pyjson.OrderedMap) (any, error) {
	number := func(name string) ([]byte, error) {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(text(jwk, name), "="))
		if err == nil && len(b) == 0 {
			err = fmt.Errorf("no %s", name)
		}
		return b, err
	}
	switch kty := text(jwk, "kty"); kty {
	case "RSA":
		n, err := number("n")
		if err != nil {
			return nil, err
		}
		e, err := number("e")
		if err != nil {
			return nil, err
		}
		exp := new(big.Int).SetBytes(e)
		if exp.BitLen() > 31 {
			return nil, errors.New("the exponent is too large")
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exp.Int64())}, nil
	case "EC":
		if crv := text(jwk, "crv"); crv != "P-256" {
			return nil, fmt.Errorf("the curve is %q", crv)
		}
		x, err := number("x")
		if err != nil {
			return nil, err
		}
		y, err := number("y")
		if err != nil {
			return nil, err
		}
		if len(x) != coordinate || len(y) != coordinate {
			return nil, errors.New("coordinates of a P-256 key have 32 bytes")
		}
		return ecdsa.ParseUncompressedPublicKey(elliptic.P256(), slices.Concat([]byte{4}, x, y))
	default:
		return nil, fmt.Errorf("its type is %q", kty)
	}
}

// segment decodes one part of a token: base64url, padded or not, in its only spelling.
func segment(s string) ([]byte, error) {
	bare := strings.TrimRight(s, "=")
	if pad := len(s) - len(bare); pad > 2 || (pad > 0 && len(s)%4 != 0) || strings.ContainsAny(bare, "\r\n") {
		return nil, errToken
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(bare)
	if err != nil {
		return nil, errToken
	}
	return b, nil
}

func object(b []byte) (*pyjson.OrderedMap, error) {
	v, err := pyjson.Loads(b)
	m, ok := v.(*pyjson.OrderedMap)
	if err != nil || !ok {
		return nil, errToken
	}
	return m, nil
}

// checkToken verifies a token with the project's public keys and returns its user.
func (s *Supabase) checkToken(ctx context.Context, token string) (string, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return "", errToken
	}
	rawHeader, err := segment(parts[0])
	if err != nil {
		return "", err
	}
	header, err := object(rawHeader)
	if err != nil {
		return "", err
	}
	if b64, _ := header.Get("b64"); b64 == false {
		return "", errToken
	}
	payload, err := segment(parts[1])
	if err != nil {
		return "", err
	}
	signature, err := segment(parts[2])
	if err != nil {
		return "", err
	}
	if err := checkHeader(header); err != nil {
		return "", err
	}
	kid := text(header, "kid")
	if kid == "" {
		return "", refused("Token missing key ID (kid) header")
	}
	key, err := s.key(ctx, kid)
	if err != nil {
		return "", err
	}
	if err := checkSignature(header, key, parts[0]+"."+parts[1], signature); err != nil {
		return "", err
	}
	claims, err := object(payload)
	if err != nil {
		return "", err
	}
	if err := s.checkClaims(claims); err != nil {
		return "", err
	}
	if sub := text(claims, "sub"); sub != "" {
		return sub, nil
	}
	return "", refused("Token valid but missing subject (sub) claim")
}

func checkHeader(header *pyjson.OrderedMap) error {
	if kid, ok := header.Get("kid"); ok {
		if _, isText := kid.(string); !isText {
			return failed("Key ID header parameter must be a string")
		}
	}
	crit, ok := header.Get("crit")
	if !ok {
		return nil
	}
	names, _ := crit.([]any)
	if len(names) == 0 {
		return failed("Invalid 'crit' header: must be a non-empty list")
	}
	for _, n := range names {
		name, ok := n.(string)
		if !ok {
			return failed("Invalid 'crit' header: values must be strings")
		}
		if name != "b64" {
			return failed("Unsupported critical extension: %s", name)
		}
		if _, ok := header.Get(name); !ok {
			return failed("Critical extension '%s' is missing from headers", name)
		}
	}
	return nil
}

func checkSignature(header *pyjson.OrderedMap, key any, signed string, signature []byte) error {
	alg, ok := header.Get("alg")
	if !ok {
		return failed("Algorithm not specified")
	}
	if alg != "RS256" && alg != "ES256" {
		return failed("The specified alg value is not allowed")
	}
	sum := sha256.Sum256([]byte(signed))
	switch k := key.(type) {
	case *rsa.PublicKey:
		if alg != "RS256" {
			break
		}
		if rsa.VerifyPKCS1v15(k, crypto.SHA256, sum[:], signature) != nil {
			return errToken
		}
		return nil
	case *ecdsa.PublicKey:
		if alg != "ES256" {
			break
		}
		if len(signature) != 2*coordinate || !ecdsa.Verify(k, sum[:], new(big.Int).SetBytes(signature[:coordinate]), new(big.Int).SetBytes(signature[coordinate:])) {
			return errToken
		}
		return nil
	}
	return failed("Expecting a PEM-formatted key.")
}

// claimTime is Python's int() of a claim.
func claimTime(v any) (float64, bool) {
	switch v := v.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int64:
		return float64(v), true
	case *big.Int:
		f, _ := new(big.Float).SetInt(v).Float64()
		return f, true
	case float64:
		return math.Trunc(v), !math.IsNaN(v) && !math.IsInf(v, 0)
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return float64(n), err == nil
	}
	return 0, false
}

func (s *Supabase) checkClaims(claims *pyjson.OrderedMap) error {
	now := float64(s.clk.Now().UnixMicro()) / 1e6
	if v, ok := claims.Get("iat"); ok {
		if t, ok := claimTime(v); !ok {
			return failed("Issued At claim (iat) must be an integer.")
		} else if t > now {
			return failed("The token is not yet valid (iat)")
		}
	}
	if v, ok := claims.Get("nbf"); ok {
		if t, ok := claimTime(v); !ok {
			return errToken
		} else if t > now {
			return failed("The token is not yet valid (nbf)")
		}
	}
	if v, ok := claims.Get("exp"); ok {
		if t, ok := claimTime(v); !ok {
			return errToken
		} else if t <= now {
			return refused("Token has expired")
		}
	}
	if iss, ok := claims.Get("iss"); !ok {
		return failed(`Token is missing the "iss" claim`)
	} else if iss != s.url+"/auth/v1" {
		return refused("Invalid token issuer")
	}
	if err := checkAudience(claims); err != nil {
		return err
	}
	if sub, ok := claims.Get("sub"); ok {
		if _, isText := sub.(string); !isText {
			return failed("Subject must be a string")
		}
	}
	if jti, ok := claims.Get("jti"); ok {
		if _, isText := jti.(string); !isText {
			return failed("JWT ID must be a string")
		}
	}
	return nil
}

func checkAudience(claims *pyjson.OrderedMap) error {
	aud, _ := claims.Get("aud")
	list := []any{aud}
	switch a := aud.(type) {
	case nil:
		return failed(`Token is missing the "aud" claim`)
	case string:
		if a == "" {
			return failed(`Token is missing the "aud" claim`)
		}
	case []any:
		if len(a) == 0 {
			return failed(`Token is missing the "aud" claim`)
		}
		list = a
	}
	for _, a := range list {
		if _, ok := a.(string); !ok {
			return refused("Invalid token audience")
		}
	}
	if !slices.Contains(list, any(audience)) {
		return refused("Invalid token audience")
	}
	return nil
}
