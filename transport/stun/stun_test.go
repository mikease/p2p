package stun

import (
	"net/netip"
	"testing"
)

func TestBindingRoundTripIPv4(t *testing.T) {
	req, tx, err := NewBindingRequest()
	if err != nil {
		t.Fatal(err)
	}
	want := netip.MustParseAddrPort("203.0.113.7:41234")
	resp, err := BindingResponse(req, want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseBindingResponse(resp, tx)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestBindingRoundTripIPv6(t *testing.T) {
	req, tx, err := NewBindingRequest()
	if err != nil {
		t.Fatal(err)
	}
	want := netip.MustParseAddrPort("[2001:db8::7]:41234")
	resp, err := BindingResponse(req, want)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseBindingResponse(resp, tx)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestBindingResponseTransaction(t *testing.T) {
	request, transaction, err := NewBindingRequest()
	if err != nil {
		t.Fatal(err)
	}
	response, err := BindingResponse(request, netip.MustParseAddrPort("203.0.113.8:41235"))
	if err != nil {
		t.Fatal(err)
	}
	got, ok := BindingResponseTransaction(response)
	if !ok || got != transaction {
		t.Fatalf("transaction=%v ok=%t; want %v", got, ok, transaction)
	}
	if _, ok := BindingResponseTransaction([]byte("not stun")); ok {
		t.Fatal("non-STUN datagram was recognized")
	}
}
