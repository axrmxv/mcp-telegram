package mcpserver

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

func TestOAuthClaimsAndCache(t *testing.T) {
	key, jwks := signer(t)
	fetches := 0
	fail := false
	v := NewVerifier(config(), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		fetches++
		if fail {
			return response(503, ""), nil
		}
		return response(200, jwks), nil
	})})
	valid := sign(t, key, claims())
	if _, err := v.Verify(context.Background(), valid, nil); err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]any{"iss": "other", "aud": "other", "sub": "intruder", "exp": 1, "iat": time.Now().Add(time.Hour).Unix()} {
		t.Run(field, func(t *testing.T) {
			c := claims()
			c[field] = value
			if _, err := v.Verify(context.Background(), sign(t, key, c), nil); err == nil {
				t.Fatal("accepted invalid claim")
			}
		})
	}
	for _, field := range []string{"exp", "iat"} {
		c := claims()
		delete(c, field)
		if _, err := v.Verify(context.Background(), sign(t, key, c), nil); err == nil {
			t.Fatal("accepted missing", field)
		}
	}
	if _, err := v.Verify(context.Background(), "custom-api-key", nil); err == nil {
		t.Fatal("accepted API key")
	}
	hmac := jwt.NewWithClaims(jwt.SigningMethodHS256, claims())
	raw, _ := hmac.SignedString([]byte("synthetic-secret"))
	if _, err := v.Verify(context.Background(), raw, nil); err == nil {
		t.Fatal("accepted HS256")
	}
	if fetches != 1 {
		t.Fatal("cache ineffective", fetches)
	}
	unknown := jwt.NewWithClaims(jwt.SigningMethodRS256, claims())
	unknown.Header["kid"] = "unknown"
	raw, _ = unknown.SignedString(key)
	_, _ = v.Verify(context.Background(), raw, nil)
	if fetches != 1 {
		t.Fatal("unknown kid bypassed throttle")
	}
	v.loaded = time.Now().Add(-6 * time.Minute)
	v.attempted = time.Now().Add(-time.Minute)
	fail = true
	if _, err := v.Verify(context.Background(), valid, nil); err == nil {
		t.Fatal("stale key accepted after failed refresh")
	}
	if len(v.keys) != 0 {
		t.Fatal("stale keys retained")
	}
}
