package relay

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestIntrospectorSendsScopedTicketAndInternalToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer signed-ticket" || r.Header.Get("X-Virtual-LAN-Internal-Token") != "internal-secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	checker := &Introspector{URL: server.URL, InternalToken: "internal-secret", Client: server.Client()}
	if err := checker.Check("room", "node", "signed-ticket"); err != nil {
		t.Fatal(err)
	}
	checker.InternalToken = "wrong"
	if err := checker.Check("room", "node", "signed-ticket"); err == nil {
		t.Fatal("invalid internal token was accepted")
	}
}
