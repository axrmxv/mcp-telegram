package app

import (
	"net/http"
	"testing"
)

func TestHTTPClientNoRedirectsOrProxy(t *testing.T) {
	client := newHTTPClient()
	defer client.CloseIdleConnections()
	if client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("environment proxy enabled")
	}
	if client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
		t.Fatal("redirect enabled")
	}
}
