package ticket

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestIssueAndVerifyScopedRoomTicket(t *testing.T) {
	manager, err := New(strings.Repeat("s", 32), 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 7, 22, 1, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return now }
	signed, err := manager.Issue("room-1", "node-1", "user-1")
	if err != nil {
		t.Fatal(err)
	}
	claims, err := manager.Verify(signed.Token, "room-1", "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if claims.UserID != "user-1" || claims.ID == "" || claims.AccessVersion != 1 || claims.AccountVersion != 1 || !signed.ExpiresAt.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("unexpected ticket: signed=%#v claims=%#v", signed, claims)
	}
	if _, err := manager.Verify(signed.Token, "other-room", "node-1"); !errors.Is(err, ErrScope) {
		t.Fatalf("wrong room error=%v; want scope mismatch", err)
	}
}

func TestIssueAuthorizedPreservesAccountSecurityVersion(t *testing.T) {
	manager, _ := New(strings.Repeat("a", 32), 10*time.Minute)
	signed, err := manager.IssueAuthorized("room-1", "node-1", "user-1", 3, 9)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := manager.Verify(signed.Token, "room-1", "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if claims.AccessVersion != 3 || claims.AccountVersion != 9 {
		t.Fatalf("unexpected authorization versions: %#v", claims)
	}
	if _, err := manager.IssueAuthorized("room-1", "node-1", "user-1", 3, 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero account version error=%v; want invalid", err)
	}
}

func TestIssueVersionedPreservesMembershipGrant(t *testing.T) {
	manager, _ := New(strings.Repeat("v", 32), 10*time.Minute)
	signed, err := manager.IssueVersioned("room-1", "node-1", "user-1", 7)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := manager.Verify(signed.Token, "room-1", "node-1")
	if err != nil {
		t.Fatal(err)
	}
	if claims.AccessVersion != 7 || claims.ID == "" {
		t.Fatalf("unexpected claims: %#v", claims)
	}
	if _, err := manager.IssueVersioned("room-1", "node-1", "user-1", 0); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero membership version error=%v; want invalid", err)
	}
}

func TestTicketRejectsTamperingAndExpiry(t *testing.T) {
	manager, _ := New(strings.Repeat("s", 32), 5*time.Minute)
	now := time.Date(2026, 7, 22, 1, 0, 0, 0, time.UTC)
	manager.now = func() time.Time { return now }
	signed, _ := manager.Issue("room-1", "node-1", "user-1")
	tampered := "A" + signed.Token[1:]
	if _, err := manager.Verify(tampered, "room-1", "node-1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("tampered ticket error=%v; want invalid", err)
	}
	now = now.Add(6 * time.Minute)
	if _, err := manager.Verify(signed.Token, "room-1", "node-1"); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired ticket error=%v; want expired", err)
	}
}

func TestTicketConfigurationRequiresStrongSecret(t *testing.T) {
	if _, err := New("short", 10*time.Minute); err == nil {
		t.Fatal("short ticket secret was accepted")
	}
}
