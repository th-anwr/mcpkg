package ratelimit

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestAllow(t *testing.T) {
	now := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	l := New(1, 3)
	l.Now = func() time.Time { return now }
	for i := 0; i < 3; i++ {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("burst call %d refused", i)
		}
	}
	if ok, wait := l.Allow("a"); ok || wait <= 0 || wait > time.Second {
		t.Fatalf("4th call: ok=%v wait=%v", ok, wait)
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Error("keys must not share a bucket")
	}
	now = now.Add(1100 * time.Millisecond)
	if ok, _ := l.Allow("a"); !ok {
		t.Error("a token should refill after a second")
	}
}

func TestClientIP(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.2:5555"
	if ClientIP(r) != "10.0.0.2" {
		t.Errorf("remote addr: %q", ClientIP(r))
	}
	r.Header.Set("X-Forwarded-For", "6.6.6.6, 203.0.113.9")
	if ClientIP(r) != "203.0.113.9" {
		t.Errorf("forwarded: %q (the forged first entry must be ignored)", ClientIP(r))
	}
}
