package api

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestLoginLimiter(t *testing.T) {
	l, now := newLoginLimiter(), time.Now()
	for range loginsPerMinute {
		if !l.allow("a", now) {
			t.Fatal("blocked too soon")
		}
	}
	if l.allow("a", now) {
		t.Error("the limit was not applied")
	}
	if !l.allow("b", now) {
		t.Error("one address blocked another")
	}
	if !l.allow("a", now.Add(time.Minute)) {
		t.Error("still blocked in the next minute")
	}
}

func TestClientIPIgnoresWhatTheClientClaims(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.0.0.1:1234"
	if got := clientIP(r); got != "10.0.0.1" {
		t.Errorf("clientIP = %s", got)
	}
	r.Header.Set("X-Forwarded-For", "1.1.1.1, 2.2.2.2")
	if got := clientIP(r); got != "2.2.2.2" {
		t.Errorf("clientIP = %s, want the address added by the proxy", got)
	}
}
