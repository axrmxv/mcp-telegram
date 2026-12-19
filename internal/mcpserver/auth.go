package mcpserver

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/modelcontextprotocol/go-sdk/auth"
)

// AuthConfig contains only public OAuth resource-server settings.
type AuthConfig struct {
	Subjects    []string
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
	refreshing        chan struct{}
}

func NewVerifier(c AuthConfig, client *http.Client) *Verifier {
	return &Verifier{config: c, client: client}
}

// cachedKey requires v.mu. A failed refresh never extends the original TTL.
func (v *Verifier) cachedKey(kid string) *rsa.PublicKey {
	if time.Since(v.loaded) >= 5*time.Minute {
		v.keys = nil
	}
	return v.keys[kid]
}

func (v *Verifier) key(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	if ctx.Err() != nil {
		return nil, auth.ErrInvalidToken
	}
	v.mu.Lock()
	if key := v.cachedKey(kid); key != nil {
		v.mu.Unlock()
		return key, nil
	}
	done := v.refreshing
	if done == nil {
		if time.Since(v.attempted) < 30*time.Second {
			v.mu.Unlock()
			return nil, auth.ErrInvalidToken
		}
		v.attempted = time.Now()
		done = make(chan struct{})
		v.refreshing = done
		go v.refresh(done)
	}
	v.mu.Unlock()

	select {
	case <-ctx.Done():
		return nil, auth.ErrInvalidToken
	case <-done:
		v.mu.Lock()
		key := v.cachedKey(kid)
		v.mu.Unlock()
		if key == nil {
			return nil, auth.ErrInvalidToken
		}
		return key, nil
	}
}

// All cache misses share one bounded refresh. Each caller can stop waiting
// independently, without canceling the request or blocking cache hits.
func (v *Verifier) refresh(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	keys, err := v.fetchKeys(ctx)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err == nil {
		v.keys = keys
		v.loaded = time.Now()
	}
	v.refreshing = nil
	close(done)
}

func (v *Verifier) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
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
	if json.Unmarshal(body, &jwks) != nil || jwks.Keys == nil {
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
	return keys, nil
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
	if err != nil || !token.Valid || claims.IssuedAt == nil || claims.Subject == "" || (claims.Subject != v.config.Subject && !slices.Contains(v.config.Subjects, claims.Subject)) {
		return nil, auth.ErrInvalidToken
	}
	return &auth.TokenInfo{Scopes: strings.Fields(claims.Scope), Expiration: claims.ExpiresAt.Time, UserID: claims.Subject}, nil
}
