package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAuthenticateRequiresLoopbackBearerToken(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	called := false
	handler := authenticate(token, http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		called = true
		response.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/healthz", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized || called {
		t.Fatalf("missing token status=%d called=%v", response.Code, called)
	}

	request = httptest.NewRequest(http.MethodGet, "http://127.0.0.1/healthz", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("Authorization", "Bearer "+token)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !called {
		t.Fatalf("valid local token status=%d called=%v", response.Code, called)
	}
}

func TestAuthenticateRejectsNonLoopbackEvenWithToken(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef"
	handler := authenticate(token, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("non-loopback request reached service handler")
	}))
	request := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/healthz", nil)
	request.RemoteAddr = "192.0.2.10:12345"
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status=%d; want unauthorized", response.Code)
	}
}
