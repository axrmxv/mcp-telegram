package mcpserver

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// AuthConfig contains only public OAuth resource-server settings.
type AuthConfig struct {
	Issuer      string
	JWKSURL     string
	ResourceURL string
	Subject     string
}

type Verifier struct {
	config            AuthConfig
	client            *http.Client
	mu                sync.Mutex
	keys              map[string]*rsa.PublicKey
	loaded, attempted time.Time
}

func NewVerifier(c AuthConfig, client *http.Client) *Verifier {
	return &Verifier{config: c, client: client}
}

func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	key := v.keys[kid]
	if time.Since(v.loaded) < 5*time.Minute && key != nil {
		return key, nil
	}
	if time.Since(v.attempted) < 30*time.Second {
		return nil, auth.ErrInvalidToken
	}
	v.attempted = time.Now()
	v.keys = nil
	v.loaded = time.Time{}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.config.JWKSURL, nil)
	if err != nil {
		return nil, auth.ErrInvalidToken
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, auth.ErrInvalidToken
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, auth.ErrInvalidToken
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1024*1024+1))
	if err != nil || len(body) > 1024*1024 {
		return nil, auth.ErrInvalidToken
	}
	var jwks struct {
		Keys []struct{ Kty, Kid, Use, Alg, N, E string }
	}
	if json.Unmarshal(body, &jwks) != nil {
		return nil, auth.ErrInvalidToken
	}
	keys := map[string]*rsa.PublicKey{}
	for _, j := range jwks.Keys {
		if j.Kty != "RSA" || j.Kid == "" || (j.Use != "" && j.Use != "sig") || (j.Alg != "" && j.Alg != "RS256") {
			continue
		}
		n, err := base64.RawURLEncoding.DecodeString(j.N)
		if err != nil {
			continue
		}
		e, err := base64.RawURLEncoding.DecodeString(j.E)
		if err != nil || len(e) > 4 {
			continue
		}
		exponent := new(big.Int).SetBytes(e).Int64()
		modulus := new(big.Int).SetBytes(n)
		if exponent < 3 || exponent > 2147483647 || exponent%2 == 0 || modulus.BitLen() < 2048 || modulus.BitLen() > 8192 {
			continue
		}
		if _, exists := keys[j.Kid]; exists {
			return nil, auth.ErrInvalidToken
		}
		keys[j.Kid] = &rsa.PublicKey{N: modulus, E: int(exponent)}
	}
	v.keys = keys
	v.loaded = time.Now()
	if key = keys[kid]; key == nil {
		return nil, auth.ErrInvalidToken
	}
	return key, nil
}

type accessClaims struct {
	jwt.RegisteredClaims
	Scope string `json:"scope"`
}

func (v *Verifier) Verify(ctx context.Context, raw string, _ *http.Request) (*auth.TokenInfo, error) {
	if len(raw) > 8192 {
		return nil, auth.ErrInvalidToken
	}
	claims := &accessClaims{}
	token, err := jwt.ParseWithClaims(raw, claims, func(t *jwt.Token) (any, error) {
		kid, ok := t.Header["kid"].(string)
		if !ok || kid == "" {
			return nil, auth.ErrInvalidToken
		}
		return v.key(ctx, kid)
	}, jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(v.config.Issuer), jwt.WithAudience(v.config.ResourceURL), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil || !token.Valid || claims.IssuedAt == nil || claims.Subject != v.config.Subject {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{Scopes: strings.Fields(claims.Scope), Expiration: claims.ExpiresAt.Time, UserID: claims.Subject}, nil
}
