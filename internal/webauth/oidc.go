package webauth

import (
	"context"
	"crypto"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	// clockSkew tolerates small clock differences with the identity provider.
	clockSkew = time.Minute
	// maxIDTokenSize bounds the work done on a token before its signature is checked.
	maxIDTokenSize = 16 << 10
	// maxDocumentSize bounds discovery, JWKS and token responses.
	maxDocumentSize = 1 << 20
	// keySetLifetime forces a periodic JWKS refresh even without unknown keys.
	keySetLifetime = 24 * time.Hour
	// discoveryRetry spaces discovery attempts after a failure.
	discoveryRetry = 10 * time.Second
	// defaultKeyRefresh spaces JWKS refreshes triggered by unknown signing keys.
	defaultKeyRefresh = 10 * time.Second
)

// providerMetadata is the subset of OpenID Provider Metadata this client uses.
type providerMetadata struct {
	Issuer                string   `json:"issuer"`
	AuthorizationEndpoint string   `json:"authorization_endpoint"`
	TokenEndpoint         string   `json:"token_endpoint"`
	JWKSURI               string   `json:"jwks_uri"`
	TokenAuthMethods      []string `json:"token_endpoint_auth_methods_supported"`
	SigningAlgorithms     []string `json:"id_token_signing_alg_values_supported"`
	ChallengeMethods      []string `json:"code_challenge_methods_supported"`
}

// supportsAuth applies the metadata default of client_secret_basic when the
// provider does not list its token endpoint authentication methods.
func (p *providerMetadata) supportsAuth(method string) bool {
	if len(p.TokenAuthMethods) == 0 {
		return method == "client_secret_basic"
	}
	return slices.Contains(p.TokenAuthMethods, method)
}

// discover loads and caches the provider metadata. Failures are retried at
// most every discoveryRetry so unauthenticated login requests cannot turn into
// a stream of outbound requests.
func (s *Service) discover(ctx context.Context) (*providerMetadata, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.provider != nil {
		return s.provider, nil
	}
	if s.now().Before(s.retryDiscovery) {
		return nil, errors.New("OpenID discovery recently failed")
	}
	provider, err := s.fetchMetadata(ctx)
	if err != nil {
		s.retryDiscovery = s.now().Add(discoveryRetry)
		return nil, err
	}
	s.provider = provider
	return provider, nil
}

func (s *Service) fetchMetadata(ctx context.Context) (*providerMetadata, error) {
	var meta providerMetadata
	if err := s.getJSON(ctx, strings.TrimSuffix(s.issuer, "/")+"/.well-known/openid-configuration", &meta); err != nil {
		return nil, fmt.Errorf("OpenID discovery: %w", err)
	}
	// OpenID Connect Discovery 1.0 section 4.3: the issuer must match exactly.
	if meta.Issuer != s.issuer {
		return nil, errors.New("OpenID discovery issuer does not match LUXMED_WEB_OIDC_ISSUER")
	}
	for _, endpoint := range []string{meta.AuthorizationEndpoint, meta.TokenEndpoint, meta.JWKSURI} {
		if !secureURL(endpoint) {
			return nil, errors.New("OpenID provider endpoints must be https URLs")
		}
	}
	if len(meta.ChallengeMethods) > 0 && !slices.Contains(meta.ChallengeMethods, "S256") {
		return nil, errors.New("OpenID provider does not support PKCE S256")
	}
	if len(meta.SigningAlgorithms) > 0 && !slices.ContainsFunc(meta.SigningAlgorithms, supportedAlgorithm) {
		return nil, errors.New("OpenID provider signs ID tokens only with unsupported algorithms")
	}
	return &meta, nil
}

func supportedAlgorithm(alg string) bool {
	return alg == "RS256" || alg == "ES256"
}

// secureURL accepts https endpoints, and http endpoints on loopback hosts for
// local development and tests.
func secureURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return false
	}
	return u.Scheme == "https" || (u.Scheme == "http" && loopbackHost(u.Hostname()))
}

func (s *Service) getJSON(ctx context.Context, endpoint string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, maxDocumentSize)).Decode(target)
}

// exchange redeems an authorization code with its PKCE verifier and returns
// the ID token. Access and refresh tokens in the response are discarded.
func (s *Service) exchange(ctx context.Context, provider *providerMetadata, code, verifier string) (string, error) {
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {s.redirectURI},
		"code_verifier": {verifier},
	}
	basic := false
	switch {
	case s.clientSecret == "":
		form.Set("client_id", s.clientID)
	case provider.supportsAuth("client_secret_basic"):
		basic = true
	case provider.supportsAuth("client_secret_post"):
		form.Set("client_id", s.clientID)
		form.Set("client_secret", s.clientSecret)
	default:
		return "", errors.New("OpenID provider offers no supported client authentication")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, provider.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		// RFC 6749 section 2.3.1 form-encodes both parts before Basic encoding.
		req.SetBasicAuth(url.QueryEscape(s.clientID), url.QueryEscape(s.clientSecret))
	}
	res, err := s.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token endpoint status %d", res.StatusCode)
	}
	var body struct {
		IDToken string `json:"id_token"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, maxDocumentSize)).Decode(&body); err != nil || body.IDToken == "" {
		return "", errors.New("token response has no ID token")
	}
	return body.IDToken, nil
}

type tokenHeader struct {
	Algorithm string   `json:"alg"`
	KeyID     string   `json:"kid"`
	Critical  []string `json:"crit"`
}

type idClaims struct {
	Issuer          string       `json:"iss"`
	Subject         string       `json:"sub"`
	Audience        audience     `json:"aud"`
	AuthorizedParty string       `json:"azp"`
	Expiry          *numericDate `json:"exp"`
	IssuedAt        *numericDate `json:"iat"`
	NotBefore       *numericDate `json:"nbf"`
	Nonce           string       `json:"nonce"`
}

// audience accepts the single-string and array forms of the aud claim.
type audience []string

func (a *audience) UnmarshalJSON(data []byte) error {
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*a = audience{single}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*a = many
	return nil
}

// numericDate is a JWT NumericDate: seconds since the epoch, possibly fractional.
type numericDate int64

func (n *numericDate) UnmarshalJSON(data []byte) error {
	var seconds float64
	if err := json.Unmarshal(data, &seconds); err != nil {
		return err
	}
	if seconds < 0 || seconds > 1<<40 {
		return errors.New("date claim out of range")
	}
	*n = numericDate(seconds)
	return nil
}

func (n numericDate) at() time.Time {
	return time.Unix(int64(n), 0)
}

// verifyIDToken checks the signature against the provider's JWKS, then the
// issuer, audience, authorized party, validity window and nonce.
func (s *Service) verifyIDToken(ctx context.Context, provider *providerMetadata, raw, nonce string) (idClaims, error) {
	var claims idClaims
	if raw == "" || len(raw) > maxIDTokenSize {
		return claims, errors.New("ID token size is invalid")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return claims, errors.New("ID token is not a signed JWT")
	}
	encoding := base64.RawURLEncoding.Strict()
	headerJSON, headerErr := encoding.DecodeString(parts[0])
	payload, payloadErr := encoding.DecodeString(parts[1])
	signature, signatureErr := encoding.DecodeString(parts[2])
	if headerErr != nil || payloadErr != nil || signatureErr != nil {
		return claims, errors.New("ID token encoding is invalid")
	}
	var header tokenHeader
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return claims, errors.New("ID token header is invalid")
	}
	if !supportedAlgorithm(header.Algorithm) || len(header.Critical) > 0 ||
		(len(provider.SigningAlgorithms) > 0 && !slices.Contains(provider.SigningAlgorithms, header.Algorithm)) {
		return claims, errors.New("ID token algorithm is not accepted")
	}
	if err := s.verifySignature(ctx, provider, header, parts[0]+"."+parts[1], signature); err != nil {
		return claims, err
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return claims, errors.New("ID token claims are invalid")
	}
	now := s.now()
	switch {
	case claims.Issuer != s.issuer:
		return claims, errors.New("ID token issuer mismatch")
	case claims.Subject == "" || len(claims.Subject) > 255:
		return claims, errors.New("ID token subject is invalid")
	case !slices.Contains(claims.Audience, s.clientID):
		return claims, errors.New("ID token audience mismatch")
	case len(claims.Audience) > 1 && claims.AuthorizedParty != s.clientID,
		claims.AuthorizedParty != "" && claims.AuthorizedParty != s.clientID:
		return claims, errors.New("ID token authorized party mismatch")
	case claims.Expiry == nil || !now.Before(claims.Expiry.at().Add(clockSkew)):
		return claims, errors.New("ID token expired")
	case claims.IssuedAt == nil || claims.IssuedAt.at().After(now.Add(clockSkew)):
		return claims, errors.New("ID token issue time is invalid")
	case claims.NotBefore != nil && claims.NotBefore.at().After(now.Add(clockSkew)):
		return claims, errors.New("ID token is not valid yet")
	case nonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonce)) != 1:
		return claims, errors.New("ID token nonce mismatch")
	}
	return claims, nil
}

func (s *Service) verifySignature(ctx context.Context, provider *providerMetadata, header tokenHeader, input string, signature []byte) error {
	verified := func(keys []verificationKey) bool {
		for _, key := range keys {
			if key.algorithm != header.Algorithm || (header.KeyID != "" && key.id != "" && key.id != header.KeyID) {
				continue
			}
			if key.verify(input, signature) {
				return true
			}
		}
		return false
	}
	keys, err := s.keySet(ctx, provider, false)
	if err != nil {
		return fmt.Errorf("JWKS: %w", err)
	}
	if verified(keys) {
		return nil
	}
	// The provider may have rotated its keys since the last fetch.
	keys, err = s.keySet(ctx, provider, true)
	if err != nil {
		return fmt.Errorf("JWKS: %w", err)
	}
	if !verified(keys) {
		return errors.New("ID token signature is invalid")
	}
	return nil
}

// keySet returns the cached JWKS, fetching it when absent or stale. A forced
// refresh is rate limited; until it is allowed the cached keys are returned.
func (s *Service) keySet(ctx context.Context, provider *providerMetadata, force bool) ([]verificationKey, error) {
	s.keysMu.Lock()
	defer s.keysMu.Unlock()
	now := s.now()
	age := now.Sub(s.keysFetched)
	if len(s.keys) > 0 && age < keySetLifetime && (!force || age < s.keyRefresh) {
		return s.keys, nil
	}
	keys, err := s.fetchKeys(ctx, provider.JWKSURI)
	if err != nil {
		if len(s.keys) > 0 && s.now().Sub(s.keysFetched) < keySetLifetime {
			return s.keys, nil
		}
		return nil, err
	}
	s.keys, s.keysFetched = keys, now
	return keys, nil
}

type jsonWebKey struct {
	Type      string `json:"kty"`
	ID        string `json:"kid"`
	Use       string `json:"use"`
	Algorithm string `json:"alg"`
	N         string `json:"n"`
	E         string `json:"e"`
	Curve     string `json:"crv"`
	X         string `json:"x"`
	Y         string `json:"y"`
}

type verificationKey struct {
	id        string
	algorithm string
	rsa       *rsa.PublicKey
	ecdsa     *ecdsa.PublicKey
}

func (s *Service) fetchKeys(ctx context.Context, endpoint string) ([]verificationKey, error) {
	var set struct {
		Keys []jsonWebKey `json:"keys"`
	}
	if err := s.getJSON(ctx, endpoint, &set); err != nil {
		return nil, err
	}
	var keys []verificationKey
	for _, jwk := range set.Keys {
		if key, ok := parseKey(jwk); ok {
			keys = append(keys, key)
		}
	}
	if len(keys) == 0 {
		return nil, errors.New("no supported signing keys")
	}
	return keys, nil
}

func decodeKeyPart(text string) ([]byte, error) {
	return base64.RawURLEncoding.DecodeString(strings.TrimRight(text, "="))
}

// parseKey accepts RSA keys of at least 2048 bits for RS256 and P-256 keys for ES256.
func parseKey(jwk jsonWebKey) (verificationKey, bool) {
	if jwk.Use != "" && jwk.Use != "sig" {
		return verificationKey{}, false
	}
	switch jwk.Type {
	case "RSA":
		if jwk.Algorithm != "" && jwk.Algorithm != "RS256" {
			return verificationKey{}, false
		}
		n, nErr := decodeKeyPart(jwk.N)
		e, eErr := decodeKeyPart(jwk.E)
		if nErr != nil || eErr != nil || len(e) == 0 || len(e) > 4 {
			return verificationKey{}, false
		}
		modulus := new(big.Int).SetBytes(n)
		exponent := 0
		for _, b := range e {
			exponent = exponent<<8 | int(b)
		}
		if modulus.BitLen() < 2048 || modulus.BitLen() > 8192 || exponent < 3 || exponent%2 == 0 {
			return verificationKey{}, false
		}
		return verificationKey{id: jwk.ID, algorithm: "RS256", rsa: &rsa.PublicKey{N: modulus, E: exponent}}, true
	case "EC":
		if jwk.Curve != "P-256" || (jwk.Algorithm != "" && jwk.Algorithm != "ES256") {
			return verificationKey{}, false
		}
		x, xErr := decodeKeyPart(jwk.X)
		y, yErr := decodeKeyPart(jwk.Y)
		if xErr != nil || yErr != nil || len(x) != 32 || len(y) != 32 {
			return verificationKey{}, false
		}
		// Reject points that are not on the curve before using the key.
		point := append(append([]byte{4}, x...), y...)
		if _, err := ecdh.P256().NewPublicKey(point); err != nil {
			return verificationKey{}, false
		}
		key := &ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(x), Y: new(big.Int).SetBytes(y)}
		return verificationKey{id: jwk.ID, algorithm: "ES256", ecdsa: key}, true
	}
	return verificationKey{}, false
}

func (k verificationKey) verify(input string, signature []byte) bool {
	digest := sha256.Sum256([]byte(input))
	switch {
	case k.rsa != nil:
		return rsa.VerifyPKCS1v15(k.rsa, crypto.SHA256, digest[:], signature) == nil
	case k.ecdsa != nil:
		if len(signature) != 64 {
			return false
		}
		r := new(big.Int).SetBytes(signature[:32])
		sum := new(big.Int).SetBytes(signature[32:])
		return ecdsa.Verify(k.ecdsa, digest[:], r, sum)
	}
	return false
}
