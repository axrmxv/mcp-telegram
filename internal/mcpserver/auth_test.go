package mcpserver

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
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

func TestJWKSFailedRefreshKeepsOnlyFreshKeys(t *testing.T) {
	_, jwks := signer(t)
	synctest.Test(t, func(t *testing.T) {
		fetches := 0
		v := NewVerifier(config(), &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			fetches++
			switch fetches {
			case 1:
				return response(200, jwks), nil
			case 2:
				return response(200, `{}`), nil
			default:
				return response(503, ""), nil
			}
		})})
		key, err := v.key(t.Context(), "test")
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			time.Sleep(30 * time.Second)
			if _, err := v.key(t.Context(), "unrecognized"); err == nil {
				t.Fatal("unknown key accepted")
			}
			if got, err := v.key(t.Context(), "test"); err != nil || got != key {
				t.Fatal("refresh failure evicted fresh key")
			}
		}
		time.Sleep(4 * time.Minute)
		if _, err := v.key(t.Context(), "test"); err == nil || fetches != 4 {
			t.Fatal("refresh failure extended original lifetime", fetches)
		}
	})
}

func TestJWKSRotationSharedAcrossRequests(t *testing.T) {
	_, jwks := signer(t)
	rotated := strings.Replace(jwks, `"kid":"test"`, `"kid":"next"`, 1)
	synctest.Test(t, func(t *testing.T) {
		fetches := 0
		release := make(chan struct{})
		v := NewVerifier(config(), &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			fetches++
			if fetches == 1 {
				return response(200, jwks), nil
			}
			if _, ok := req.Context().Deadline(); !ok {
				t.Error("refresh must have a deadline")
			}
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-release:
				return response(200, rotated), nil
			}
		})})
		if _, err := v.key(t.Context(), "test"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(30 * time.Second)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		lookup := func(ctx context.Context, kid string) <-chan error {
			done := make(chan error, 1)
			go func() { _, err := v.key(ctx, kid); done <- err }()
			return done
		}
		first := lookup(ctx, "next")
		synctest.Wait()
		second := lookup(t.Context(), "next")
		current := lookup(t.Context(), "test")
		cancel()
		synctest.Wait()
		if len(first) != 1 || <-first == nil || len(current) != 1 || <-current != nil || len(second) != 0 {
			close(release)
			t.Fatal("only the uncanceled cache miss should still be waiting")
		}
		close(release)
		if err := <-second; err != nil || fetches != 2 {
			t.Fatal("refresh not shared", fetches, err)
		}
		if _, err := v.key(t.Context(), "test"); err == nil {
			t.Fatal("replaced key still available")
		}
	})
}
